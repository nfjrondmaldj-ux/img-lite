package tgbot

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTelegramErrorsDoNotExposeUpstreamDetails(t *testing.T) {
	const token = "offline-token-marker"
	const detail = "offline-upstream-marker"
	for _, tc := range []struct {
		name      string
		transport offlineBot
		useGetMe  bool
		want      string
	}{
		{"getMe transport", func(*http.Request) (*http.Response, error) { return nil, errors.New(detail) }, true, "连接 Telegram API 失败"},
		{"getMe rejected", func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{"ok":false,"description":"` + detail + `"}`))}, nil
		}, true, "Bot Token 无效"},
		{"getFile rejected", func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"ok":false,"description":"` + detail + `"}`))}, nil
		}, false, "获取文件路径失败"},
		{"download transport", func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				return nil, errors.New(detail)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"file_path":"photo.jpg"}}`))}, nil
		}, false, "下载"},
		{"download body", func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(failingTelegramBody{})}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"file_path":"photo.jpg"}}`))}, nil
		}, false, "读取"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(nil, nil, nil, nil, nil, nil)
			m.httpCli.Transport = tc.transport
			var got string
			if tc.useGetMe {
				m.pollLoop(t.Context(), token)
				_, _, got = m.Status()
			} else {
				_, err := m.downloadTGFile(t.Context(), token, "fixture")
				if err == nil {
					t.Fatal("expected error")
				}
				got = err.Error()
			}
			if !strings.Contains(got, tc.want) || strings.Contains(got, token) || strings.Contains(got, detail) || strings.Contains(got, "https://") {
				t.Errorf("unsafe or unhelpful error: %q", got)
			}
		})
	}
}

type failingTelegramBody struct{}

func (failingTelegramBody) Read([]byte) (int, error) { return 0, errors.New("offline-upstream-marker") }
