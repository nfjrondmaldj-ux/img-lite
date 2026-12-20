package tgbot

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func TestBoundAccountModeFollowsCurrentStatus(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	u, err := s.CreateUser("member", "member@example.test", "unused", "user", 1<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	const chatID int64 = 606
	if err := s.BindUserTelegram(u.ID, chatID, "member"); err != nil {
		t.Fatal(err)
	}
	m := NewManager(s, nil, nil, nil, func(u *model.User) bool { return u.AllowOriginal }, nil)
	var button string
	var lastText string
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		var payload struct {
			Text   string
			Markup struct {
				Rows [][]struct {
					Data string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		lastText = payload.Text
		for _, row := range payload.Markup.Rows {
			for _, entry := range row {
				button = entry.Data
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":77}}`))}, nil
	})
	const token = "offline-fixture"
	saveOfflineBot(t, s, token, true)
	m.activeToken = token
	from := tgUser{ID: chatID}
	chat := tgChat{ID: chatID, Type: "private"}
	msg := &tgMessage{Chat: chat, From: &from, Text: "/mode"}
	m.handleMessage(t.Context(), token, msg)
	if button == "" {
		t.Fatal("active member has no mode button")
	}
	if err := s.AdminUpdateUser(u.ID, "user", "disabled", 1<<20, true, ""); err != nil {
		t.Fatal(err)
	}
	button, saved := "", button
	m.handleMessage(t.Context(), token, msg)
	if button != "" {
		t.Error("disabled member received mode controls")
	}
	cb := &tgCallbackQuery{From: from, Message: &tgMessage{Chat: chat, MessageID: 77}, Data: saved}
	m.handleCallback(t.Context(), token, cb)
	got, err := s.GetUserByID(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Preferences.TGDefaultOriginal || strings.Contains(lastText, "已切换") {
		t.Error("disabled member's mode must not change")
	}
	if err := s.AdminUpdateUser(u.ID, "user", "active", 1<<20, true, ""); err != nil {
		t.Fatal(err)
	}
	m.handleMessage(t.Context(), token, msg)
	if button == "" {
		t.Fatal("restored member has no mode button")
	}
	cb.Data = button
	m.handleCallback(t.Context(), token, cb)
	got, err = s.GetUserByID(u.ID)
	if err != nil || !got.Preferences.TGDefaultOriginal {
		t.Fatalf("restored member's mode did not change: %v", err)
	}
}
