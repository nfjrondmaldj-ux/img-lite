package tgbot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"

	"img-lite/internal/db"
)

type writeBotReply struct {
	Text    string
	Protect bool `json:"protect_content"`
	Markup  struct {
		Rows [][]struct {
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

func TestExpiredAdminWriteAfterAnotherPreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s, err := db.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		const token = "offline-fixture"
		cfg, rev, err := s.ReadSettingsForUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TGBotEnabled, cfg.TGBotToken, cfg.TGAdminEnabled, cfg.TGAdminEpoch = true, token, true, "test-read"
		cfg.TGAdminWriteEnabled, cfg.TGAdminWriteEpoch = true, "test-write"
		if err := s.SaveSettings(ctx, rev, cfg); err != nil {
			t.Fatal(err)
		}
		m := NewManager(s, nil, nil, nil, nil, nil)
		m.activeToken = token
		m.admin.grants = make(map[int64]adminGrant)
		enroll := func(name string, chat int64) db.TGAdminIdentity {
			u, err := s.CreateUser(name, name+"@example.test", "unused", "admin", 0, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.BindUserTelegram(u.ID, chat, name); err != nil {
				t.Fatal(err)
			}
			id, ok := m.adminIdentity(ctx, token, chat)
			if !ok {
				t.Fatal("missing test admin")
			}
			m.admin.grants[id.UserID] = adminGrant{id: id}
			return id
		}
		a, b := enroll("first", 101), enroll("second", 102)
		target, err := s.CreateUser("member", "member@example.test", "unused", "user", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		saved := slog.Default()
		defer slog.SetDefault(saved)
		slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
		preview := func(id db.TGAdminIdentity, mid int64) string {
			m.previewAdminWrite(ctx, token, id, []string{"disable", fmt.Sprint(target.ID)}, func(string, any) int64 { return mid })
			p := m.admin.writes[id.ChatID]
			if p.messageID != mid {
				t.Fatal("missing preview")
			}
			return adminWritePrefix + p.key + ":"
		}
		click := func(chat, mid int64, data string) {
			cb := &tgCallbackQuery{From: tgUser{ID: chat}, Data: data, Message: &tgMessage{MessageID: mid, Date: 1, Chat: tgChat{ID: chat, Type: "private"}}}
			if !m.handleAdminWriteCallback(ctx, token, cb, func(string) {}) {
				t.Fatal("unhandled callback")
			}
		}
		for i, choice := range []string{"no", "yes"} {
			mid := int64(i + 1)
			key := preview(a, mid)
			time.Sleep(61 * time.Second)
			other := preview(b, mid)
			click(b.ChatID, mid, key+"yes")
			click(a.ChatID, mid+1, key+"yes")
			if log.Len() != 0 {
				t.Fatal("unmatched or canceled click was logged")
			}
			click(a.ChatID, mid, key+choice)
			click(a.ChatID, mid, key+"yes")
			if m.admin.writes[b.ChatID].key+":" != strings.TrimPrefix(other, adminWritePrefix) {
				t.Fatal("other preview lost")
			}
			click(b.ChatID, mid, other+"no")
		}
		u, err := s.GetUserByID(target.ID)
		var n int
		if err != nil || u.Status != "active" || s.DB().QueryRow(`SELECT COUNT(*) FROM tg_admin_audit`).Scan(&n) != nil || n != 0 {
			t.Fatal("expired write changed account or committed audit")
		}
		var event struct {
			Actor  int64  `json:"actor_id"`
			Target int64  `json:"target_id"`
			Result string `json:"result"`
			Action string `json:"action"`
		}
		if json.Unmarshal(log.Bytes(), &event) != nil || event.Actor != a.UserID || event.Target != target.ID || event.Result != "expired" || event.Action != "disable" || strings.Contains(log.String(), "@example.test") || strings.Contains(log.String(), adminWritePrefix) {
			t.Fatal("expected exactly one redacted expired confirmation audit")
		}
		// A moves to a new chat. B takes over the old one and establishes
		// both a fresh write and a receipt before A confirms the new chat.
		rebind := func(old db.TGAdminIdentity, chat int64) db.TGAdminIdentity {
			if err := s.BindUserTelegram(old.UserID, chat, "fixture"); err != nil {
				t.Fatal(err)
			}
			id, ok := m.adminIdentity(ctx, token, chat)
			if !ok || id.UserID != old.UserID {
				t.Fatal("rebind failed")
			}
			return id
		}
		confirm := func(id db.TGAdminIdentity) {
			u, err := s.GetUserByID(id.UserID)
			if err != nil {
				t.Fatal(err)
			}
			m.admin.pending = map[int64]adminChallenge{id.UserID: {id: id, code: "test", until: time.Now().Add(time.Minute)}}
			if !m.ConfirmAdminBinding(ctx, u, "test") {
				t.Fatal("confirmation failed")
			}
		}
		log.Reset()
		preview(a, 3)
		next := rebind(a, 103)
		b = rebind(b, a.ChatID)
		confirm(b)
		if _, ok := m.admin.writes[b.ChatID]; ok {
			t.Error("retained previous holder's preview")
		}
		expired := preview(b, 4)
		time.Sleep(61 * time.Second)
		current := preview(b, 5)
		confirm(next)
		click(b.ChatID, 4, expired+"yes")
		click(b.ChatID, 4, expired+"yes")
		if json.Unmarshal(log.Bytes(), &event) != nil || event.Actor != b.UserID || event.Result != "expired" {
			t.Error("new holder's receipt lost")
		}
		if adminWritePrefix+m.admin.writes[b.ChatID].key+":" != current {
			t.Error("new holder's pending write lost")
		}
		click(b.ChatID, 5, current+"no")
		if _, ok := m.admin.writes[b.ChatID]; ok {
			t.Fatal("cancel did not consume pending write")
		}

	})
}

func TestPrivateAdminWriteConfirmation(t *testing.T) {
	ctx := t.Context()
	var auditLog bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&auditLog, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	owner, err := s.CreateUser("owner", "owner@example.test", "unused", "admin", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.CreateUser("target", "target@example.test", "unused", "user", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	const chat int64 = 10101
	const token = "offline-fixture"
	if err := s.BindUserTelegram(owner.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(target.ID, chat+1, "fixture-user"); err != nil {
		t.Fatal(err)
	}
	setPolicy := func(write bool, epoch string) {
		t.Helper()
		cfg, err := s.ReadSettings()
		if err != nil {
			t.Fatal(err)
		}
		cfg.TGBotEnabled, cfg.TGBotToken, cfg.TGAdminEnabled, cfg.TGAdminEpoch = true, token, true, "test-read"
		cfg.TGAdminWriteEnabled, cfg.TGAdminWriteEpoch = write, epoch
		_, snapshot, err := s.ReadSettingsForUpdate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SaveSettings(t.Context(), snapshot, cfg); err != nil {
			t.Fatal(err)
		}
	}
	setPolicy(false, "test-off")
	m := NewManager(s, nil, nil, nil, nil, nil)
	m.activeToken = token
	var mu sync.Mutex
	var replies map[int64]writeBotReply = make(map[int64]writeBotReply)
	var rejectPreview bool
	var seq int64 = 100
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		var payload writeBotReply
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			if rejectPreview && len(payload.Markup.Rows) != 0 {
				return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"ok":false}`))}, nil
			}
			seq++
			replies[seq] = payload
		} else if !strings.HasSuffix(r.URL.Path, "/answerCallbackQuery") {
			return nil, fmt.Errorf("unexpected mock call")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, seq)))}, nil
	})
	msg := func(m *Manager, text string, sender, dest int64, kind string, forwarded bool) (int64, writeBotReply) {
		t.Helper()
		before := seq
		msg := &tgMessage{MessageID: 1, From: &tgUser{ID: sender}, Chat: tgChat{ID: dest, Type: kind}, Text: text}
		if forwarded {
			msg.ForwardDate = 1
		}
		m.handleMessage(ctx, token, msg)
		if before == seq {
			return 0, writeBotReply{}
		}
		return seq, replies[seq]
	}
	person := func(text string) (int64, writeBotReply) { return msg(m, text, chat, chat, "private", false) }
	grant := func(m *Manager) {
		t.Helper()
		_, challenge := msg(m, "/adminbind", chat, chat, "private", false)
		_, tail, ok := strings.Cut(challenge.Text, "<code>")
		code, _, closed := strings.Cut(tail, "</code>")
		u, err := s.GetUserByID(owner.ID)
		if err != nil || !ok || !closed || !m.ConfirmAdminBinding(ctx, u, code) {
			t.Fatal("fixture enrollment failed", err)
		}
	}
	click := func(m *Manager, mid, sender, dest int64, kind, data string) {
		m.handleCallback(ctx, token, &tgCallbackQuery{ID: "offline", From: tgUser{ID: sender}, Data: data,
			Message: &tgMessage{MessageID: mid, Date: 1, Chat: tgChat{ID: dest, Type: kind}}})
	}
	assertState := func(status string, quota int64, audits int) {
		t.Helper()
		u, err := s.GetUserByID(target.ID)
		var count int
		auditErr := s.DB().QueryRow(`SELECT COUNT(*) FROM tg_admin_audit WHERE target_id=?`, target.ID).Scan(&count)
		if err != nil || auditErr != nil || u.Status != status || u.QuotaBytes != quota || count != audits {
			t.Fatalf("unexpected account or audit state: want %s/%d/%d; audits=%d, errors=%v/%v", status, quota, audits, count, err, auditErr)
		}
	}
	checkNoButtons := func(reply writeBotReply) {
		t.Helper()
		if len(reply.Markup.Rows) != 0 {
			t.Fatal("unexpected write buttons")
		}
	}
	preview := func(cmd string, fragments ...string) (int64, string, string) {
		t.Helper()
		mid, reply := person(cmd)
		rows := reply.Markup.Rows
		if mid <= 0 || !reply.Protect || len(rows) != 1 || len(rows[0]) != 2 {
			t.Fatalf("expected protected confirmation and cancel preview: %q", reply.Text)
		}
		for _, want := range append(fragments, "target", "60 秒") {
			if !strings.Contains(reply.Text, want) {
				t.Fatalf("missing %q in preview %q", want, reply.Text)
			}
		}
		yes, no := rows[0][0].Data, rows[0][1].Data
		if yes == "" || no == "" || yes == no || len(yes) > 64 || len(no) > 64 {
			t.Fatal("invalid confirmation buttons")
		}
		return mid, yes, no
	}
	disable := fmt.Sprintf("/adminwrite disable %d", target.ID)
	restore := fmt.Sprintf("/adminwrite restore %d", target.ID)
	quota := fmt.Sprintf("/adminwrite quota %d 8", target.ID)
	grant(m)
	_, reply := person(disable)
	checkNoButtons(reply)
	assertState("active", 0, 0)
	setPolicy(true, "test-write-1")
	for _, denied := range []struct {
		sender, dest int64
		kind         string
		forwarded    bool
	}{
		{chat + 1, chat + 1, "private", false}, {chat + 2, chat + 2, "private", false}, {chat, chat, "group", false}, {chat, chat, "private", true},
	} {
		_, reply := msg(m, disable, denied.sender, denied.dest, denied.kind, denied.forwarded)
		checkNoButtons(reply)
		if strings.Contains(reply.Text, "target") {
			t.Fatal("unauthorized sender saw target")
		}
	}
	for _, cmd := range []string{fmt.Sprintf("/adminwrite disable %d", owner.ID), fmt.Sprintf("/adminwrite quota %d 0", target.ID), fmt.Sprintf("/adminwrite delete %d", target.ID)} {
		_, reply := person(cmd)
		checkNoButtons(reply)
	}
	t.Run("legacy username", func(t *testing.T) {
		long, err := s.CreateUser("<&"+strings.Repeat("🖼", 4000), "legacy@example.test", "unused", "user", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		_, r := person(fmt.Sprintf("/adminwrite disable %d", long.ID))
		if len(utf16.Encode([]rune(html.UnescapeString(r.Text)))) > 4096 || !strings.Contains(r.Text, "&lt;&amp;") ||
			!strings.Contains(r.Text, fmt.Sprintf("…（ID：%d）", long.ID)) || len(r.Markup.Rows) != 1 || !r.Protect {
			t.Fatal("legacy preview exceeds limit or loses target identity, escaping or buttons")
		}
	})
	t.Run("preview delivery failure", func(t *testing.T) {
		rejectPreview = true
		defer func() { rejectPreview = false }()
		_, r := person(disable)
		if !r.Protect || r.Text != "确认消息发送失败，请重试。" || len(r.Markup.Rows) != 0 || len(m.admin.writes) != 0 {
			t.Fatal("failed preview must leave no pending write and send a short protected notice")
		}
	})
	mid, yes, no := preview(disable, "正常", "已停用", "历史公开链接")
	assertState("active", 0, 0)
	click(m, mid+1, chat, chat, "private", yes)
	click(m, mid, chat+1, chat, "private", yes)
	click(m, mid, chat, chat, "group", yes)
	assertState("active", 0, 0)
	click(m, mid, chat, chat, "private", no)
	click(m, mid, chat, chat, "private", yes)
	assertState("active", 0, 0)
	oldMid, oldYes, _ := preview(disable, "已停用")
	mid, yes, _ = preview(disable, "已停用")
	click(m, oldMid, chat, chat, "private", oldYes)
	assertState("active", 0, 0)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { click(m, mid, chat, chat, "private", yes) })
	}
	wg.Wait()
	assertState("disabled", 0, 1)
	mid, yes, _ = preview(restore, "已停用", "正常")
	setPolicy(false, "test-write-off")
	setPolicy(true, "test-write-2")
	click(m, mid, chat, chat, "private", yes)
	assertState("disabled", 0, 1)
	mid, yes, _ = preview(restore, "正常")
	restarted := NewManager(s, nil, nil, nil, nil, nil)
	restarted.activeToken = token
	restarted.httpCli.Transport = m.httpCli.Transport
	grant(restarted)
	click(restarted, mid, chat, chat, "private", yes)
	assertState("disabled", 0, 1)
	click(m, mid, chat, chat, "private", yes)
	assertState("active", 0, 2)
	mid, yes, _ = preview(quota, "不限", "8 MiB")
	if _, err := s.DB().Exec(`CREATE TRIGGER fixture_block_audit BEFORE INSERT ON tg_admin_audit BEGIN SELECT RAISE(ABORT, 'fixture database message'); END`); err != nil {
		t.Fatal(err)
	}
	click(m, mid, chat, chat, "private", yes)
	if text := replies[seq].Text; strings.Contains(text, "fixture database message") || strings.Contains(text, "已生效") {
		t.Fatalf("failure gave misleading or raw output: %q", text)
	}
	assertState("active", 0, 2)
	if _, err := s.DB().Exec(`DROP TRIGGER fixture_block_audit`); err != nil {
		t.Fatal(err)
	}
	click(m, mid, chat, chat, "private", yes)
	assertState("active", 0, 2)
	mid, yes, _ = preview(quota, "8 MiB")
	// Simulate failed settings reads in the disposable SQLite fixture.
	if _, err := s.DB().Exec(`ALTER TABLE settings RENAME TO fixture_settings`); err != nil {
		t.Fatal(err)
	}
	click(m, mid+1, chat, chat, "private", yes)
	click(m, mid, chat, chat, "private", yes)
	if _, err := s.DB().Exec(`ALTER TABLE fixture_settings RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	assertState("active", 0, 2)
	click(m, mid, chat, chat, "private", yes)
	assertState("active", 0, 2)
	mid, yes, _ = preview(quota, "8 MiB")
	click(m, mid, chat, chat, "private", yes)
	assertState("active", 8<<20, 3)

	rawAudit := auditLog.String()
	dec := json.NewDecoder(strings.NewReader(rawAudit))
	for _, want := range []struct{ action, old, new, result string }{
		{"restore", "disabled", "active", "stale"},
		{"quota", "0", "8388608", "unconfirmed"},
		{"quota", "0", "8388608", "authorization_unavailable"},
	} {
		var event struct {
			Time     string `json:"time"`
			ActorID  int64  `json:"actor_id"`
			TargetID int64  `json:"target_id"`
			Action   string `json:"action"`
			Old      string `json:"old_value"`
			New      string `json:"new_value"`
			Result   string `json:"result"`
		}
		if err := dec.Decode(&event); err != nil {
			t.Fatalf("missing failed confirmation audit: %v", err)
		}
		if event.Time == "" || event.ActorID != owner.ID || event.TargetID != target.ID || event.Action != want.action || event.Old != want.old || event.New != want.new || event.Result != want.result {
			t.Errorf("incorrect failure audit fields: %+v", event)
		}
	}
	var unexpected any
	if err := dec.Decode(&unexpected); err != io.EOF {
		t.Errorf("unexpected audit log event or malformed data: %v", err)
	}
	// Audit must never include the upstream DB exception or user contact details.
	if strings.Contains(rawAudit, "fixture database message") || strings.Contains(rawAudit, "no such table") || strings.Contains(rawAudit, "@example.test") || strings.Contains(rawAudit, token) {
		t.Error("failure audit included a raw database error or private data")
	}
}
