package tgbot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

type offlineBot func(*http.Request) (*http.Response, error)

func (f offlineBot) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPrivateAdminPanelRequiresSeparateConfirmation(t *testing.T) {
	ctx := context.Background()
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	u, err := s.CreateUser("owner", "owner@example.test", "unused", "admin", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	const chat int64 = 10101
	const token = "offline-fixture"
	if err := s.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	setPolicy := func(on bool) {
		t.Helper()
		// Independent fixture setup: persisted JSON is the real store input.
		raw, err := json.Marshal(map[string]any{"tg_bot_enabled": true, "tg_bot_token": token, "tg_admin_enabled": on, "tg_admin_epoch": "fixture-epoch"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().Exec(`DELETE FROM settings WHERE k = 'system'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().Exec(`INSERT INTO settings (k,v,updated_at) VALUES ('system',?,0)`, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	var sent []string
	var markup map[string][][]map[string]string
	var protected bool
	m := NewManager(s, nil, nil, nil, nil, nil)
	m.activeToken = token // Never start polling a network service.
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		var msg struct {
			Text      string
			Markup    map[string][][]map[string]string `json:"reply_markup"`
			Protected bool                             `json:"protect_content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, msg.Text)
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			markup, protected = msg.Markup, msg.Protected
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":77}}`))}, nil
	})
	message := func(text, chatType string, sender int64) string {
		t.Helper()
		sent = nil
		m.handleMessage(ctx, token, &tgMessage{MessageID: 1, From: &tgUser{ID: sender}, Chat: tgChat{ID: chat, Type: chatType}, Text: text})
		return strings.Join(sent, "\n")
	}
	deny := func(text string) {
		t.Helper()
		if strings.Contains(text, "站点管理") {
			t.Fatalf("unexpected management output: %q", text)
		}
	}
	setPolicy(false)
	t.Run("legacy default album", func(t *testing.T) {
		other, err := s.CreateUser("peer-album", "peer-album@example.test", "unused", "user", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		album, err := s.CreateAlbum(other.ID, "other-album", "")
		if err != nil {
			t.Fatal(err)
		}
		// A stale preference now points to a reused ID. Guard the read
		// even before the upgrade cleanup has run.
		if _, err := s.DB().Exec(`UPDATE users SET tg_album_id=? WHERE id IN (?,?)`, album.ID, u.ID, other.ID); err != nil {
			t.Fatal(err)
		}
		if got := message("/me", "private", chat); !strings.Contains(got, "默认相册：未分类") || strings.Contains(got, album.Name) {
			t.Error("foreign default album displayed")
		}
		reopened, err := db.NewStore(s.DataDir())
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		for user, want := range map[int64]int64{u.ID: 0, other.ID: album.ID} {
			current, err := s.GetUserByID(user)
			if err != nil || current.TGAlbumID != want {
				t.Errorf("default album not reconciled for %d", user)
			}
		}
		if err := s.DeleteAlbum(album.ID, other.ID, false); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteUser(other.ID); err != nil {
			t.Fatal(err)
		}
	})
	deny(message("/admin", "private", chat))
	setPolicy(true)
	deny(message("/help", "private", chat)) // Legacy binding is not a grant.
	challenge := message("/adminbind", "private", chat)
	_, tail, ok := strings.Cut(challenge, "<code>")
	code, _, closed := strings.Cut(tail, "</code>")
	if !ok || !closed || len(code) < 20 {
		t.Fatalf("no private enrollment challenge: %q", challenge)
	}
	confirm, ok := any(m).(interface {
		ConfirmAdminBinding(context.Context, *model.User, string) bool
	})
	if !ok {
		t.Fatal("web confirmation unavailable")
	}
	bound, err := s.GetUserByID(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !confirm.ConfirmAdminBinding(ctx, bound, code) || confirm.ConfirmAdminBinding(ctx, bound, code) {
		t.Fatal("expected exactly one confirmation")
	}
	day := time.Now().UTC().Truncate(24 * time.Hour).Unix()
	addImage := func(id int, strategy, bytes, at int64) {
		t.Helper()
		name := fmt.Sprintf("fixture-%d.png", id)
		if _, err := s.DB().Exec(`INSERT INTO images (img_key,strategy_id,origin_name,stored_path,mime_type,extension,size_bytes,created_at) VALUES (?,?,?,?,?,?,?,?)`, name, strategy, name, name, "image/png", "png", bytes, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO strategies (id,name,driver,config_json,created_at) VALUES (99,'offline-external','s3','{}',0)`); err != nil {
		t.Fatal(err)
	}
	addImage(1, 1, 100, day-1)
	addImage(2, 99, 200, day)
	addImage(3, 999, 300, day+24*60*60)
	ordinary, err := s.CreateUser("Exact.Name", "private@example.test", "unused", "user", 1024, false)
	if err != nil {
		t.Fatal(err)
	}
	legacyName := strings.Repeat("旧", 100) + "<&尾"
	for i, username := range []string{"Display  Name", "name@local", "123", legacyName} {
		if _, err := s.CreateUser(username, fmt.Sprintf("lookup-%d@example.test", i), "unused", "user", 0, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`UPDATE users SET created_at=? WHERE id=?`, day-1, u.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"/stats", []string{"全站概况", "本地：100 B", "外部：200 B", "未知：300 B"}},
		{"/today", []string{"UTC", "新增账号：5", "现存今日上传：1"}},
		{"/status", []string{"上传状态", "未知"}},
		{"/user Exact.Name", []string{"Exact.Name", "正常", "1.0 KB"}},
		{fmt.Sprintf("/user %d", ordinary.ID), []string{"Exact.Name", "用户查询"}},
		{fmt.Sprintf("/user id %d", ordinary.ID), []string{"用户名：Exact.Name"}},
		{"/user name Display  Name", []string{"用户名：Display  Name"}},
		{"/user name Display Name", []string{"未找到"}},
		{"/user name name@local", []string{"用户名：name@local"}},
		{"/user name 123", []string{"用户名：123"}},
		{"/user name " + legacyName, []string{"用户名：" + strings.Repeat("旧", 100) + "&lt;&amp;尾"}},
		{"/user name private@example.test", []string{"未找到"}},
		{"/user id -1", []string{"请输入数字 ID 或精准用户名"}},
		{"/user exact.name", []string{"未找到"}},
		{"/user Exact", []string{"未找到"}},
		{"/user private@example.test", []string{"请输入数字 ID 或精准用户名"}},
	} {
		got := message(tc.text, "private", chat)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q in %q", tc.text, want, got)
			}
		}
		if strings.Contains(got, "private@example.test") || strings.Contains(got, "fixture-1.png") {
			t.Errorf("unexpected private fields in %q", got)
		}
	}
	wideName := strings.Repeat("🟢", 2100) + "尾"
	wideUser, err := s.CreateUser(wideName, "wide@example.test", "unused", "user", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := message("/user name "+wideName, "private", chat); !strings.Contains(got, "请输入数字 ID 或精准用户名") {
		t.Error("command over Telegram text limit did not return usage")
	}
	if got := message(fmt.Sprintf("/user id %d", wideUser.ID), "private", chat); !strings.Contains(got, "…\n状态：正常") || len(utf16.Encode([]rune(got))) > 4096 {
		t.Error("long stored username was not safely shortened for display")
	}
	if !strings.Contains(message("/admin", "private", chat), "站点管理") {
		t.Fatal("confirmed admin did not receive a panel")
	}
	if !protected {
		t.Error("panel must request Telegram content protection")
	}
	rows := markup["inline_keyboard"]
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 2 {
		t.Fatal("expected all four panel buttons")
	}
	data := rows[0][0]["callback_data"]
	clickData := func(data string, mid, actor int64, kind string) string {
		t.Helper()
		sent = nil
		m.handleCallback(ctx, token, &tgCallbackQuery{ID: "offline", From: tgUser{ID: actor}, Data: data,
			Message: &tgMessage{MessageID: mid, Date: 1, Chat: tgChat{ID: chat, Type: kind}}})
		return strings.Join(sent, "\n")
	}
	click := func(mid, actor int64, kind string) string {
		return clickData(data, mid, actor, kind)
	}
	if got := click(77, chat, "private"); !strings.Contains(got, "全站概况") || !protected {
		t.Error("valid click did not receive protected statistics")
	}
	for _, tc := range []struct{ data, want string }{
		{rows[0][1]["callback_data"], "今日变化"},
		{rows[1][0]["callback_data"], "上传状态"},
		{rows[1][1]["callback_data"], "请输入数字 ID 或精准用户名"},
	} {
		if len(tc.data) > 64 || !strings.Contains(clickData(tc.data, 77, chat, "private"), tc.want) || !protected {
			t.Errorf("button did not receive protected reply for %q", tc.want)
		}
	}
	m.uploadStatus = func(context.Context) (AdminUploadStatus, error) {
		setPolicy(false) // Simulate revocation while the status query is being served.
		return AdminUploadStatus{Mode: "balanced", Waiting: 12345}, nil
	}
	if got := message("/status", "private", chat); !strings.Contains(got, adminDenied) || strings.Contains(got, "12345") {
		t.Error("status reply was not suppressed after authorization changed")
	}
	m.uploadStatus = nil
	setPolicy(true) // Restore the test fixture for the role-revocation check below.
	for _, got := range []string{click(78, chat, "private"), click(77, chat+1, "private"), click(77, chat, "group")} {
		if strings.Contains(got, "全站概况") {
			t.Error("unrelated callback received statistics")
		}
	}
	deny(message("/admin", "group", chat))
	deny(message("/admin", "private", chat+1))
	if err := s.AdminUpdateUser(u.ID, "user", "active", 0, false, ""); err != nil {
		t.Fatal(err)
	}
	deny(message("/admin", "private", chat))
	if strings.Contains(click(77, chat, "private"), "全站概况") {
		t.Error("revoked panel received statistics")
	}
	if err := s.AdminUpdateUser(u.ID, "admin", "active", 0, false, ""); err != nil {
		t.Fatal(err)
	}
	deny(message("/admin", "private", chat))
}
