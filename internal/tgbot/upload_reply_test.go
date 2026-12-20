package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
)

func TestUploadReplyUsesOnlyApprovedMessages(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const token = "offline-upload-bot"
	const chatID int64 = 987
	cfg, snapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg.TGBotEnabled, cfg.TGBotToken = true, token
	if err := s.SaveSettings(t.Context(), snapshot, cfg); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser("uploader", "upload@example.test", "unused", "user", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID, chatID, "fixture"); err != nil {
		t.Fatal(err)
	}
	const marker = "offline-storage-detail"
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"unknown", errors.New(marker), "❌ 上传处理失败，请稍后重试。"},
		{"commit uncertain", db.ErrImageCommitUnknown, "⚠️ 无法确认是否已保存，请先检查图库，避免重复上传。"},
		{"wrapped commit uncertain", fmt.Errorf("%s: %w", marker, db.ErrImageCommitUnknown), "⚠️ 无法确认是否已保存，请先检查图库，避免重复上传。"},
		{"image limit", fmt.Errorf("%s: %w", marker, imaging.ErrImageLimit), "❌ 图片超过站点处理限制。"},
		{"timeout", fmt.Errorf("%s: %w", marker, context.DeadlineExceeded), "❌ 暂时无法处理图片，请稍后重试。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			m := NewManager(s, func(context.Context, db.TGAccount, *model.User, string, []byte, int64, bool) (*model.Image, error) {
				called = true
				return nil, tc.err
			}, nil, nil, func(*model.User) bool { return false }, nil)
			m.activeToken = token
			var text string
			m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
				var body string
				switch {
				case strings.HasSuffix(r.URL.Path, "/getFile"):
					body = `{"ok":true,"result":{"file_path":"fixture.jpg"}}`
				case r.Method == http.MethodGet:
					body = "offline-file"
				case strings.HasSuffix(r.URL.Path, "/sendMessage"):
					var payload struct{ Text string }
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					text = payload.Text
					body = `{"ok":true,"result":{"message_id":77}}`
				default:
					t.Fatalf("unexpected offline request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			m.handleMessage(t.Context(), token, &tgMessage{From: &tgUser{ID: chatID}, Chat: tgChat{ID: chatID, Type: "private"}, Document: &tgDocument{FileID: "fixture", FileName: "fixture.jpg"}})
			if !called || text != tc.want {
				t.Fatalf("upload called=%t, reply=%q, want %q", called, text, tc.want)
			}
		})
	}
}
