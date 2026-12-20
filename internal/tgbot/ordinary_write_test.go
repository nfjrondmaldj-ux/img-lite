package tgbot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func TestOrdinaryImageMutationErrorsStayPrivate(t *testing.T) {
	s, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const token = "offline-image-fixture"
	const chat int64 = 91101
	saveOfflineBot(t, s, token, true)
	u, err := s.CreateUser("member", "member@example.test", "unused", "user", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	const marker = "synthetic-upstream-detail"
	m := NewManager(s, nil, func(context.Context, db.TGAccount, string) error {
		return errors.New(marker)
	}, func(context.Context, db.TGAccount, string) (string, error) {
		return "", errors.New(marker)
	}, nil, nil)
	m.activeToken = token
	m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(b), marker) {
			t.Error("image mutation returned an internal transport detail")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	for _, data := range []string{"vis:owned-fixture", "del:owned-fixture"} {
		m.handleCallback(t.Context(), token, &tgCallbackQuery{From: tgUser{ID: chat}, Message: &tgMessage{Chat: tgChat{ID: chat, Type: "private"}}, Data: data})
	}
}

func TestModeSaveRequiresUnchangedBotAndAccount(t *testing.T) {
	for _, name := range []string{"unchanged", "bot restarted", "account rebound", "account suspended and restored", "original permission removed"} {
		t.Run(name, func(t *testing.T) {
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
			const chat int64 = 702
			const token = "offline-mode"
			u, err := s.CreateUser("member", "member@example.test", "unused", "user", 0, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.BindUserTelegram(u.ID, chat, "member"); err != nil {
				t.Fatal(err)
			}
			saveOfflineBot(t, other, token, true)
			m := NewManager(s, nil, nil, nil, func(u *model.User) bool {
				switch name {
				case "bot restarted":
					saveOfflineBot(t, other, token, false)
					saveOfflineBot(t, other, token, true)
				case "account rebound":
					if err := other.UnbindUserTelegram(u.ID); err != nil {
						t.Fatal(err)
					}
					if err := other.BindUserTelegram(u.ID, chat, "member"); err != nil {
						t.Fatal(err)
					}
				case "account suspended and restored":
					if err := other.AdminUpdateUser(u.ID, "user", "disabled", 0, true, ""); err != nil {
						t.Fatal(err)
					}
					if err := other.AdminUpdateUser(u.ID, "user", "active", 0, true, ""); err != nil {
						t.Fatal(err)
					}
				case "original permission removed":
					if err := other.AdminUpdateUser(u.ID, "user", "active", 0, false, ""); err != nil {
						t.Fatal(err)
					}
				}
				return u.AllowOriginal
			}, nil)
			m.activeToken = token
			var success bool
			m.httpCli.Transport = offlineBot(func(r *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				success = success || strings.Contains(string(b), "已切换") || strings.Contains(string(b), "已将您的")
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":77}}`))}, nil
			})
			m.handleCallback(t.Context(), token, &tgCallbackQuery{From: tgUser{ID: chat}, Message: &tgMessage{Chat: tgChat{ID: chat, Type: "private"}, MessageID: 77}, Data: "mode:orig"})
			got, err := s.GetUserByID(u.ID)
			want := name == "unchanged"
			if err != nil || got.Preferences.TGDefaultOriginal != want || success != want {
				t.Fatalf("mode write or reply did not respect current authorization: success reply=%t, error=%v", success, err)
			}
		})
	}
}
