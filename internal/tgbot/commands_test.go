package tgbot

import (
	"context"
	"encoding/json"
	"fmt"
	"img-lite/internal/db"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

const menuToken = "offline-fixture"

func fixtureMenu(t *testing.T) *Manager {
	t.Helper()
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err = s.DB().Exec(`INSERT INTO settings (k,v,updated_at) VALUES ('system',?,0)`, `{"tg_bot_enabled":true,"tg_bot_token":"offline-fixture","tg_admin_enabled":true,"tg_admin_epoch":"a","tg_admin_write_enabled":true,"tg_admin_write_epoch":"w"}`); err != nil {
		t.Fatal(err)
	}
	m := NewManager(s, nil, nil, nil, nil, nil)
	m.activeToken = menuToken
	return m
}
func menuResp(s string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(s))}
}
func TestMenuStartup(t *testing.T) {
	m := fixtureMenu(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sent := make(chan string, 1)
	poll := make(chan bool, 1)
	done := make(chan struct{})
	transport := offlineBot(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			return menuResp(`{"ok":true,"result":{"id":123,"username":"fixture"}}`), nil
		case strings.HasSuffix(r.URL.Path, "/setMyCommands"):
			b, _ := io.ReadAll(r.Body)
			sent <- string(b)
			<-r.Context().Done()
			return nil, r.Context().Err()
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			poll <- true
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return menuResp(`{"ok":true,"result":true}`), nil
	})
	m.httpCli.Transport = transport
	m.pollCli.Transport = transport
	go func() { defer close(done); m.pollLoop(ctx, menuToken) }()
	defer func() { cancel(); <-done }()
	select {
	case <-poll:
	case <-ctx.Done():
		t.Fatal("menu blocked polling")
	}
	select {
	case raw := <-sent:
		var v struct {
			Scope    struct{ Type string }
			Commands []struct{ Command, Description string }
		}
		if json.Unmarshal([]byte(raw), &v) != nil || v.Scope.Type != "all_private_chats" {
			t.Fatal(raw)
		}
		var names []string
		for _, item := range v.Commands {
			if item.Description == "" {
				t.Fatal(raw)
			}
			names = append(names, item.Command)
		}
		if strings.Join(names, ",") != "start,help,bind,me,mode,albums,fetch" {
			t.Fatal(names)
		}
	case <-ctx.Done():
		t.Fatal("no private shortcut registration")
	}
}
func TestMenuLongRetryAfter(t *testing.T) {
	m := fixtureMenu(t)
	for _, tc := range []struct {
		seconds int64
		want    time.Duration
	}{
		{172800, 48 * time.Hour},
		{math.MaxInt64, time.Duration(math.MaxInt64)},
	} {
		m.httpCli.Transport = offlineBot(func(*http.Request) (*http.Response, error) {
			r := menuResp(fmt.Sprintf(`{"ok":false,"parameters":{"retry_after":%d}}`, tc.seconds))
			r.StatusCode = http.StatusTooManyRequests
			return r, nil
		})
		if got := m.syncMenus(t.Context(), menuToken, 123, map[int64]menuLevel{}); got != tc.want {
			t.Errorf("retry_after=%d: got %v want %v", tc.seconds, got, tc.want)
		}
	}
}

// Each timed lookup consults its parent deadline before querying the store.
type menuLookupContext struct {
	context.Context
	beforeLookup func()
}

func (c menuLookupContext) Deadline() (time.Time, bool) {
	c.beforeLookup()
	return c.Context.Deadline()
}

func TestMenuScopes(t *testing.T) {
	m := fixtureMenu(t)
	ctx := t.Context()
	s := m.store
	u, err := s.CreateUser("owner", "owner@example.test", "unused", "admin", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	const chat = 10101
	if err = s.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	id, ok := m.adminIdentity(ctx, menuToken, chat)
	if !ok {
		t.Fatal("identity")
	}
	var calls []string
	fail := false
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		var v struct {
			Scope struct {
				Type string
				Chat int64 `json:"chat_id"`
			}
			Commands []botCommand
		}
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		if v.Scope.Type != "chat" || v.Scope.Chat != chat {
			t.Fatal(v.Scope)
		}
		var keys []string
		for _, command := range v.Commands {
			keys = append(keys, command.Command)
		}
		if strings.HasSuffix(r.URL.Path, "/deleteMyCommands") {
			keys = append(keys, "clear")
		}
		calls = append(calls, strings.Join(keys, ","))
		if fail {
			resp := menuResp(`{"ok":false,"parameters":{"retry_after":123}}`)
			resp.StatusCode = 429
			return resp, nil
		}
		return menuResp(`{"ok":true,"result":true}`), nil
	})
	cache := map[int64]menuLevel{0: menuPublic}
	sync := func(want string) time.Duration {
		t.Helper()
		calls = nil
		d := m.syncMenus(ctx, menuToken, 123, cache)
		if strings.Join(calls, ";") != want {
			t.Fatalf("want %s got %v", want, calls)
		}
		return d
	}
	sync("") // normal binding alone cannot get an admin menu
	m.admin.grants = map[int64]adminGrant{u.ID: {id: id}}
	const ro = "start,help,bind,me,mode,albums,fetch,admin,stats,today,status,user"
	const rw = ro + ",adminwrite"
	var raw string
	if err := s.DB().QueryRow(`SELECT v FROM settings WHERE k='system'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		lookup         int
		from, to, want string
	}{
		// currentBot, adminIdentity, policy, final publication check.
		{"disabled", 3, `"tg_admin_enabled":true`, `"tg_admin_enabled":false`, ""},
		{"epoch", 3, `"a"`, `"b"`, ""},
		{"token", 3, menuToken, "rotated", ""},
		{"unreadable", 3, `{`, `!`, ""},
		{"bot-disabled", 3, `"tg_bot_enabled":true`, `"tg_bot_enabled":false`, ""},
		{"final-disabled", 4, `"tg_admin_enabled":true`, `"tg_admin_enabled":false`, ""},
		{"final-epoch", 4, `"a"`, `"b"`, ""},
		{"final-read-only", 4, `"tg_admin_write_enabled":true`, `"tg_admin_write_enabled":false`, ro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := func(v string) {
				if _, err := s.DB().Exec(`UPDATE settings SET v=? WHERE k='system'`, v); err != nil {
					t.Fatal(err)
				}
			}
			defer set(raw)
			changed := strings.Replace(raw, tc.from, tc.to, 1)
			n := 0
			probe := menuLookupContext{ctx, func() {
				n++
				switch n {
				case tc.lookup:
					set(changed)
				case tc.lookup + 1:
					set(raw) // only one snapshot is invalid
				}
			}}
			calls = nil
			local := map[int64]menuLevel{0: menuPublic}
			m.syncMenus(probe, menuToken, 123, local)
			if changed == raw || n < tc.lookup {
				t.Fatal("policy change not exercised")
			}
			got := strings.Join(calls, ";")
			if got != tc.want && !(tc.want == "" && got == "clear") || tc.want == "" && local[chat] >= menuRead {
				t.Fatalf("published %q cached %v want %q", got, local[chat], tc.want)
			}
		})
	}
	sync(rw)
	sync("")
	if _, err = s.DB().Exec(`UPDATE settings SET v=replace(v,'"tg_admin_write_enabled":true','"tg_admin_write_enabled":false') WHERE k='system'`); err != nil {
		t.Fatal(err)
	}
	sync(ro)
	m.admin = adminState{}
	cache = map[int64]menuLevel{0: menuPublic}
	m.syncMenus(ctx, menuToken, 124, cache)
	if len(calls) != 1 {
		t.Fatal("cross-bot cleanup")
	}
	fail = true
	if sync("clear") != 123*time.Second {
		t.Fatal("ignored retry_after")
	}
	fail = false
	sync("clear")
	sync("")
	m.admin.grants = map[int64]adminGrant{u.ID: {id: id}}
	sync(ro)
	if _, err = s.DB().Exec(`UPDATE users SET tg_admin_revision=tg_admin_revision+1 WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	sync("clear")
	sync("")
}
