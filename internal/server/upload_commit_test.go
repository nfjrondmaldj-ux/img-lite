package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func TestRejectedUploadPreservesSameTemplate(t *testing.T) {
	s, u := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.PathTemplate = "constant/cover"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	_, err := s.store.DB().Exec(`CREATE TRIGGER reject_fixture BEFORE INSERT ON images WHEN NEW.origin_name='reject.png' BEGIN SELECT RAISE(ABORT, 'fixture rejected'); END`)
	if err != nil {
		t.Fatal(err)
	}
	raw := protectionPNG(t, 32, 32)
	no := false
	send := func(name string) (*model.Image, error) {
		return s.HandleBytesUpload(t.Context(), "http://example.invalid", "telegram", u, name, raw, UploadOverrides{ConvertWebP: &no})
	}
	first, err := send("prior.png")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.store.DataDir(), "uploads", first.StoredPath)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rejected := make(chan error, 1)
	go func() { _, e := send("reject.png"); rejected <- e }()
	other, err := send("second.png")
	failure := <-rejected
	if failure == nil {
		t.Fatal("trigger did not reject upload")
	}
	after, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(before, after) {
		t.Fatalf("prior object changed: %v", e)
	}
	if err != nil || other.StoredPath == first.StoredPath {
		t.Fatalf("second upload did not receive its own object: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.store.DataDir(), "uploads", other.StoredPath)); err != nil {
		t.Fatal(err)
	}
}

func TestCancelWhileWaitingForUploadTransaction(t *testing.T) {
	s, u := protectionStore(t)
	pool := s.store.DB()
	pool.SetMaxOpenConns(1)
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	img := &model.Image{Key: "cancel", StoredPath: "cancel.png", SizeBytes: 5, OriginSizeBytes: 5, UserID: u.ID}
	done := make(chan error, 1)
	start := pool.Stats().WaitCount
	go func() { done <- s.commitUpload(ctx, img, false) }()
	deadline := time.Now().Add(2 * time.Second)
	for pool.Stats().WaitCount == start {
		if time.Now().After(deadline) {
			t.Fatal("not waiting for database")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		conn.Close()
		t.Fatalf("cancellation ignored, commit returned %v", <-done)
	}
	conn.Close()
	current, err := s.store.GetUserByID(u.ID)
	if err != nil || current.UsedBytes != u.UsedBytes || img.ID != 0 {
		t.Fatal("unexpected debit or record", err)
	}
}

func TestOriginalUploadChecksCurrentGrantAtCommit(t *testing.T) {
	for _, path := range []string{"/api/app/upload", "/api/v1/upload", "telegram"} {
		t.Run(path, func(t *testing.T) {
			s, _ := protectionStore(t)
			owner, err := s.store.CreateUser("owner", "owner@example.invalid", "", "user", 1<<20, true)
			if err != nil {
				t.Fatal(err)
			}
			other, err := db.NewStore(s.store.DataDir())
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			change := make(chan error, 1)
			moderator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				change <- other.AdminUpdateUser(owner.ID, "user", "active", 1<<20, false, "")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"safe\":true}"}}]}`)
			}))
			defer moderator.Close()
			cfg := s.store.GetSettings()
			cfg.OriginalUploadPolicy, cfg.ConvertToWebP = "whitelist", false
			cfg.AIModScope, cfg.AIModEndpoint, cfg.AIModAPIKey = "non_admin", moderator.URL, "isolated-fixture"
			cfg.TGBotEnabled, cfg.TGBotToken = true, "isolated-fixture"
			if err := saveFixtureSettings(t, s.store, cfg); err != nil {
				t.Fatal(err)
			}
			raw := protectionPNG(t, 32, 32)
			var accepted bool
			if path == "telegram" {
				if err := s.store.BindUserTelegram(owner.ID, 1066, "fixture"); err != nil {
					t.Fatal(err)
				}
				user, account, err := s.store.ReadTGAccount(t.Context(), cfg.TGBotToken, 1066)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.HandleBytesUpload(t.Context(), "http://example.invalid", "telegram", user, "fixture.png", raw, UploadOverrides{tgAccount: &account})
				accepted = err == nil
			} else {
				r := protectionMultipart(t, path, raw)
				if path == "/api/app/upload" {
					cookie := httptest.NewRecorder()
					s.setSessionCookie(cookie, r, owner.ID)
					r.AddCookie(cookie.Result().Cookies()[0])
				} else {
					token, _, err := s.store.CreateAPIToken(owner.ID, "fixture")
					if err != nil {
						t.Fatal(err)
					}
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				accepted = w.Code < 300
			}
			select {
			case err := <-change:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("fixture did not reach the processing checkpoint")
			}
			if accepted {
				t.Error("upload used an out-of-date original grant")
			}
			current, err := s.store.GetUserByID(owner.ID)
			if err != nil || current.UsedBytes != 0 || current.ImageCount != 0 {
				t.Errorf("rejected upload changed account counters: %v", err)
			}
			for _, dir := range []string{"uploads", "thumbs"} {
				root := filepath.Join(s.store.DataDir(), dir)
				if err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
					if err == nil && !d.IsDir() {
						t.Errorf("rejected upload left an object in %s", dir)
					}
					return err
				}); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
		})
	}
}
