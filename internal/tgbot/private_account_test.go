package tgbot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func TestOrdinaryAccountPrivateChat(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	u, err := s.CreateUser("member", "member@example.test", "unused", "user", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	const token = "offline-fixture"
	const chatID int64 = 606
	saveOfflineBot(t, s, token, true)
	var uploads int
	m := NewManager(s, func(context.Context, db.TGAccount, *model.User, string, []byte, int64, bool) (*model.Image, error) {
		uploads++
		return &model.Image{}, nil
	}, nil, nil, func(*model.User) bool { return true }, nil)
	m.activeToken = token
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		body := `{"ok":true,"result":{"message_id":77}}`
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			body = `{"ok":true,"result":{"file_path":"photo.jpg"}}`
		}
		if r.Method == http.MethodGet {
			body = "fixture"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	direct := tgMessage{Chat: tgChat{ID: chatID, Type: "private"}, From: &tgUser{ID: chatID}}
	for _, tc := range []struct {
		name   string
		change func(*tgMessage)
	}{
		{"group", func(msg *tgMessage) { msg.Chat.Type = "group"; msg.Chat.ID = -606 }},
		{"mismatched sender", func(msg *tgMessage) { msg.From = &tgUser{ID: 607} }},
		{"missing sender", func(msg *tgMessage) { msg.From = nil }},
		{"bot sender", func(msg *tgMessage) { msg.From = &tgUser{ID: chatID, IsBot: true} }},
		{"forwarded", func(msg *tgMessage) { msg.ForwardDate = 1 }},
		{"via bot", func(msg *tgMessage) { msg.ViaBot = &tgUser{IsBot: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.UnbindUserTelegram(u.ID); err != nil {
				t.Fatal(err)
			}
			valid := direct
			valid.Text = "/bind " + m.CreateBindCode(t.Context(), u.ID)
			invalid := valid
			tc.change(&invalid)
			m.handleMessage(t.Context(), token, &invalid)
			got, err := s.GetUserByID(u.ID)
			if err != nil || got.TGChatID != 0 {
				t.Errorf("rejected context changed binding: %+v, %v", got, err)
			}
			m.handleMessage(t.Context(), token, &valid)
			got, err = s.GetUserByID(u.ID)
			if err != nil || got.TGChatID != chatID {
				t.Fatalf("valid private binding failed: %+v, %v", got, err)
			}
		})
	}
	t.Run("uploads", func(t *testing.T) {
		if err := s.BindUserTelegram(u.ID, -606, "legacy"); err != nil {
			t.Fatal(err)
		}
		photo := direct
		photo.Photo = []tgPhotoSize{{FileID: "fixture"}}
		photo.ForwardOrigin = []byte(`{"type":"user"}`)
		group := photo
		group.Chat = tgChat{ID: -606, Type: "group"}
		m.handleMessage(t.Context(), token, &group)
		if uploads != 0 {
			t.Error("legacy group binding received account service")
		}
		if err := s.BindUserTelegram(u.ID, chatID, "member"); err != nil {
			t.Fatal(err)
		}
		before := uploads
		m.handleMessage(t.Context(), token, &photo)
		if uploads != before+1 {
			t.Error("forwarded picture in own private chat was not uploaded")
		}
	})
	t.Run("buttons", func(t *testing.T) {
		for _, cb := range []tgCallbackQuery{
			{Message: &tgMessage{Chat: direct.Chat}, From: tgUser{ID: 607}, Data: "mode:orig"},
			{Message: &tgMessage{Chat: direct.Chat}, From: tgUser{ID: chatID, IsBot: true}, Data: "mode:orig"},
		} {
			m.handleCallback(t.Context(), token, &cb)
			got, err := s.GetUserByID(u.ID)
			if err != nil || got.Preferences.TGDefaultOriginal {
				t.Fatalf("invalid callback changed settings: %v", err)
			}
		}
	})
}
