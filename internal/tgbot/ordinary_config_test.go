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

func saveOfflineBot(t *testing.T, s *db.Store, token string, enabled bool) {
	t.Helper()
	cfg, snapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg.TGBotEnabled, cfg.TGBotToken = enabled, token
	if err := s.SaveSettings(t.Context(), snapshot, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestOrdinaryUpdatesRequireCurrentBotConfiguration(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	other, err := db.NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	u, err := s.CreateUser("member", "member@example.test", "unused", "user", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	const chat int64 = 606
	const token = "offline-fixture"
	saveOfflineBot(t, other, token, true)
	var calls, uploads int
	var restartDuringDownload, revokeDuringDownload bool
	m := NewManager(s, func(context.Context, db.TGAccount, *model.User, string, []byte, int64, bool) (*model.Image, error) {
		uploads++
		return &model.Image{}, nil
	}, nil, nil, func(*model.User) bool { return true }, nil)
	m.activeToken = token
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		calls++
		body := `{"ok":true,"result":{"message_id":77}}`
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			body = `{"ok":true,"result":{"file_path":"fixture.jpg"}}`
		} else if r.Method == http.MethodGet {
			if restartDuringDownload {
				saveOfflineBot(t, other, token, false)
				saveOfflineBot(t, other, token, true)
			}
			if revokeDuringDownload {
				saveOfflineBot(t, other, "offline-replacement", true)
			}
			body = "fixture"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	from := tgUser{ID: chat}
	private := tgChat{ID: chat, Type: "private"}
	bind := &tgMessage{Chat: private, From: &from, Text: "/bind " + m.CreateBindCode(t.Context(), u.ID)}
	callback := &tgCallbackQuery{From: from, Message: &tgMessage{Chat: private}, Data: "mode:orig"}
	photo := &tgMessage{Chat: private, From: &from, Photo: []tgPhotoSize{{FileID: "fixture"}}}
	assertUser := func(wantChat int64) {
		t.Helper()
		got, err := s.GetUserByID(u.ID)
		if err != nil || got.TGChatID != wantChat || got.Preferences.TGDefaultOriginal {
			t.Fatalf("wrong account state after offline update: %v", err)
		}
	}
	saveOfflineBot(t, other, token, false)
	m.handleMessage(t.Context(), token, bind)
	assertUser(0)
	if calls != 0 {
		t.Fatal("disabled ordinary bot attempted a response")
	}
	saveOfflineBot(t, other, token, true)
	m.handleMessage(t.Context(), token, bind)
	assertUser(0)
	bind.Text = "/bind " + m.CreateBindCode(t.Context(), u.ID)
	m.handleMessage(t.Context(), token, bind)
	assertUser(chat)
	m.handleMessage(t.Context(), token, photo)
	if uploads != 1 {
		t.Fatal("current Bot upload did not run")
	}
	before := calls
	saveOfflineBot(t, other, "offline-replacement", true)
	m.handleCallback(t.Context(), token, callback)
	m.handleMessage(t.Context(), token, photo)
	assertUser(chat)
	if calls != before || uploads != 1 {
		t.Fatal("stale ordinary Bot dispatched an operation")
	}
	saveOfflineBot(t, other, token, true)
	restartDuringDownload = true
	m.handleMessage(t.Context(), token, photo)
	if uploads != 1 {
		t.Error("Bot restarted during download but previous upload still ran")
	}
	restartDuringDownload = false
	revokeDuringDownload = true
	beforeUploads := uploads
	m.handleMessage(t.Context(), token, photo)
	if uploads != beforeUploads {
		t.Fatal("config changed during download but upload still ran")
	}
}
