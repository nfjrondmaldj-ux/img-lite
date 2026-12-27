package tgbot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func TestParseURLFetchMessage(t *testing.T) {
	t.Run("pure single url", func(t *testing.T) {
		urls, explicit, rawMod, album, ok := parseURLFetchMessage("https://example.com/a.png")
		if !ok || explicit || rawMod != nil || album != "" || strings.Join(urls, ",") != "https://example.com/a.png" {
			t.Fatalf("got urls=%v explicit=%v raw=%v album=%q ok=%v", urls, explicit, rawMod, album, ok)
		}
	})

	t.Run("pure multi url with flags and album", func(t *testing.T) {
		urls, explicit, rawMod, album, ok := parseURLFetchMessage("https://a.example/1.jpg\nhttps://b.example/2.png). /raw #风景")
		if !ok || explicit || rawMod == nil || !*rawMod || album != "风景" || strings.Join(urls, ",") != "https://a.example/1.jpg,https://b.example/2.png" {
			t.Fatalf("got urls=%v explicit=%v raw=%v album=%q ok=%v", urls, explicit, rawMod, album, ok)
		}
	})

	t.Run("mixed prose ignored", func(t *testing.T) {
		if _, _, _, _, ok := parseURLFetchMessage("看这张图 https://example.com/a.png 不错吧"); ok {
			t.Fatal("mixed prose must not auto-trigger url fetch")
		}
	})

	t.Run("explicit fetch command with and without url", func(t *testing.T) {
		urls, explicit, rawMod, album, ok := parseURLFetchMessage("/fetch@mybot https://example.com/p, /webp #截图")
		if !ok || !explicit || rawMod == nil || *rawMod || album != "截图" || strings.Join(urls, ",") != "https://example.com/p" {
			t.Fatalf("got urls=%v explicit=%v raw=%v album=%q ok=%v", urls, explicit, rawMod, album, ok)
		}
		urls, explicit, _, _, ok = parseURLFetchMessage("/fetch")
		if !ok || !explicit || len(urls) != 0 {
			t.Fatalf("bare /fetch should return usage trigger, got urls=%v explicit=%v ok=%v", urls, explicit, ok)
		}
	})
}

func TestHandleMessageURLFetch(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const token = "offline-fetch-bot"
	const chatID int64 = 55555
	cfg, snap, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg.TGBotEnabled, cfg.TGBotToken = true, token
	if err := s.SaveSettings(t.Context(), snap, cfg); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser("fetcher", "fetch@example.test", "unused", "user", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID, chatID, "fixture"); err != nil {
		t.Fatal(err)
	}

	var fetched []string
	var target int64
	var replies []string
	var allow = true
	var fetchErr error

	m := NewManager(s, nil, nil, nil, func(*model.User) bool { return true }, nil)
	m.activeToken = token
	m.SetURLFetch(func(_ context.Context, _ db.TGAccount, _ *model.User, rawURL string, albumID int64, _ bool) (*model.Image, error) {
		target = albumID
		fetched = append(fetched, rawURL)
		if fetchErr != nil {
			return nil, fetchErr
		}
		return &model.Image{
			Key: "k1", Extension: "webp", SizeBytes: 1024, OriginSizeBytes: 2048,
			Links: model.ImageLinks{
				URL: "https://i.example.test/i/1.webp", Markdown: "![](https://i.example.test/i/1.webp)",
				BBCode: "[img]https://i.example.test/i/1.webp[/img]", HTML: `<img src="https://i.example.test/i/1.webp" />`,
			},
		}, nil
	}, func(*model.User) bool { return allow })

	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var payload struct{ Text string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			replies = append(replies, payload.Text)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1}}`))}, nil
	})

	send := func(msg *tgMessage) {
		msg.From = &tgUser{ID: chatID}
		msg.Chat = tgChat{ID: chatID, Type: "private"}
		m.handleMessage(t.Context(), token, msg)
	}

	// 1. Mixed prose ignored silently.
	send(&tgMessage{Text: "hello https://example.com/a.png"})
	if len(fetched) != 0 || len(replies) != 0 {
		t.Fatalf("mixed prose should be ignored: fetched=%v replies=%v", fetched, replies)
	}

	// 2. Forwarded pure URL auto-triggers.
	send(&tgMessage{Text: "https://example.com/fwd.png", ForwardDate: 1700000000})
	if strings.Join(fetched, ",") != "https://example.com/fwd.png" || len(replies) != 1 || !strings.Contains(replies[0], "上传成功") {
		t.Fatalf("forwarded url failed: fetched=%v replies=%v", fetched, replies)
	}

	// 3. Disallowed: bare URL ignored, explicit /fetch replies permission error.
	fetched, replies, allow = nil, nil, false
	send(&tgMessage{Text: "https://example.com/x.png"})
	if len(fetched) != 0 || len(replies) != 0 {
		t.Fatalf("disallowed bare url should be ignored: fetched=%v replies=%v", fetched, replies)
	}
	send(&tgMessage{Text: "/fetch https://example.com/x.png"})
	if len(fetched) != 0 || len(replies) != 1 || !strings.Contains(replies[0], "未对您的账号开放") {
		t.Fatalf("disallowed /fetch reply mismatch: fetched=%v replies=%v", fetched, replies)
	}

	// 4. More than 5 URLs capped at 5.
	fetched, replies, allow = nil, nil, true
	send(&tgMessage{Text: "https://e.test/1 https://e.test/2 https://e.test/3 https://e.test/4 https://e.test/5 https://e.test/6"})
	if len(fetched) != 5 {
		t.Fatalf("expected cap at 5 urls, got %d: %v", len(fetched), fetched)
	}

	defaults, err := s.CreateAlbum(u.ID, "Default", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateAlbum(u.ID, "Travel", "")
	if err != nil {
		t.Fatal(err)
	}
	full, err := s.CreateAlbum(u.ID, "Travel  Photos", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE users SET tg_album_id = ? WHERE id = ?`, defaults.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want int64
	}{
		{"https://e.test/a", defaults.ID},
		{"/fetch https://e.test/a #travel", other.ID},
		{"/fetch https://e.test/a #Travel  Photos", full.ID},
		{"/fetch@mybot #Travel  Photos /raw https://e.test/a", full.ID},
	} {
		fetched = nil
		send(&tgMessage{Text: tc.text})
		if len(fetched) != 1 || target != tc.want {
			t.Errorf("%s: fetched=%v album=%d want=%d", tc.text, fetched, target, tc.want)
		}
	}
	checkRejected := func(text, reason string) {
		t.Helper()
		fetched, replies = nil, nil
		send(&tgMessage{Text: text})
		if len(fetched) != 0 || len(replies) != 1 || !strings.Contains(replies[0], reason) {
			t.Errorf("%s: fetched=%v replies=%v", text, fetched, replies)
		}
	}
	checkRejected("https://e.test/a https://e.test/b #missing", "相册不存在")
	checkRejected("/fetch #Travel Missing https://e.test/a", "相册不存在")
	checkRejected("/fetch https://e.test/a #Travel #Default", "相册")
	checkRejected("/fetch # https://e.test/a", "相册")
	checkRejected("/fetch #Travel https://e.test/a Photos", "相册")
	for _, name := range []string{"travel", "Default"} {
		if _, err := s.CreateAlbum(u.ID, name, ""); err != nil {
			t.Fatal(err)
		}
		checkRejected("/fetch https://e.test/a #"+name, "相册")
	}
	if _, err := s.DB().Exec(`ALTER TABLE albums RENAME TO unavailable_albums`); err != nil {
		t.Fatal(err)
	}
	checkRejected("/fetch https://e.test/a #Travel", "相册查询失败")

	// 5. Sanitized error reply for blocked SSRF URL.
	fetched, replies, fetchErr = nil, nil, ErrURLBlocked
	send(&tgMessage{Text: "/fetch https://example.com/internal"})
	if len(replies) != 1 || !strings.Contains(replies[0], "已拦截内网或本机域名") {
		t.Fatalf("unexpected blocked reply: %v", replies)
	}
}
