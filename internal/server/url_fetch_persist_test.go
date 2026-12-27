package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"img-lite/internal/tgbot"
)

func TestPersistURLFetchPartialSave(t *testing.T) {
	s, admin := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	const path = "/api/app/admin/settings"
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"url_fetch_policy": "off"}, http.StatusOK)
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"site_name": "legacy"}, http.StatusOK)
	for _, val := range []any{"", nil, "future"} {
		resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"url_fetch_policy": val}, http.StatusBadRequest)
	}
	if got := s.store.GetSettings(); got.URLFetchPolicy != "off" || got.SiteName != "legacy" {
		t.Fatal("partial save changed policy")
	}
}

func TestPersistURLFetch(t *testing.T) {
	for _, kind := range []string{"web", "tg", "guest", "demoted", "foreign", "missing", "unreadable", "deleted", "ok"} {
		t.Run(kind, func(t *testing.T) {
			s, store := newFetchTestServer(t)
			role := "user"
			if kind == "demoted" {
				role = "admin"
			}
			u, err := store.CreateUser("alice", "alice@example.test", "unused", role, 1<<20, false)
			if err != nil {
				t.Fatal(err)
			}
			cfg := store.GetSettings()
			cfg.AllowGuestUpload, cfg.CaptchaOnGuestUpload, cfg.ConvertToWebP = true, false, true
			cfg.URLFetchPolicy = "all"
			if kind == "demoted" {
				cfg.URLFetchPolicy = "admin_only"
			}
			cfg.TGBotEnabled, cfg.TGBotToken = true, "fixture"
			if err := saveFixtureSettings(t, store, cfg); err != nil {
				t.Fatal(err)
			}
			album, err := store.CreateAlbum(u.ID, "target", "")
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string) {
				t.Helper()
				if _, err := store.DB().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			// The SQLite settings write lock is acquired inside the insert transaction,
			// after processing and storage. Simulate a changed snapshot at that boundary.
			var mutation string
			id := album.ID
			switch kind {
			case "web", "tg":
				mutation = `UPDATE settings SET v=json_set(v,'$.url_fetch_policy','off')`
			case "guest":
				id = 0
				mutation = `UPDATE settings SET v=json_set(v,'$.allow_guest_upload',0)`
			case "demoted":
				mutation = `UPDATE users SET role='user'`
			case "deleted":
				mutation = `DELETE FROM albums`
			case "missing":
				id++
			case "foreign":
				exec(`UPDATE albums SET user_id=user_id+1`)
			case "unreadable":
				exec(`ALTER TABLE albums RENAME TO hidden_albums`)
			}
			if mutation != "" {
				exec(`CREATE TRIGGER change_at_lock AFTER UPDATE OF updated_at ON settings BEGIN ` + mutation + `; END`)
			}
			data := testPNGBytes(t, 16, 16)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(data)
			}))
			defer ts.Close()
			s.remoteIPAllowed = func(a netip.Addr) bool { return a.IsLoopback() }
			var accepted bool
			if kind == "tg" {
				if err := store.BindUserTelegram(u.ID, 123, "fixture"); err != nil {
					t.Fatal(err)
				}
				user, account, err := store.ReadTGAccount(t.Context(), cfg.TGBotToken, 123)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.handleTelegramURLFetch(t.Context(), account, user, ts.URL+"/pic.png", id, false)
				accepted = err == nil
			} else {
				r := httptest.NewRequest(http.MethodPost, "/api/app/upload-url", strings.NewReader(fmt.Sprintf(`{"url":%q,"album_id":%d}`, ts.URL+"/pic.png", id)))
				r.Header.Set("Content-Type", "application/json")
				if kind != "guest" {
					cookie := httptest.NewRecorder()
					s.setSessionCookie(cookie, r, u.ID)
					r.AddCookie(cookie.Result().Cookies()[0])
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				accepted = w.Code == 200
			}
			var count, used int64
			if err := store.DB().QueryRow(`SELECT (SELECT count(*) FROM images),used_bytes FROM users WHERE id=?`, u.ID).Scan(&count, &used); err != nil {
				t.Fatal(err)
			}
			if kind == "ok" {
				if !accepted || count != 1 || used == 0 {
					t.Fatal("valid fetch failed")
				}
				return
			}
			if accepted || count != 0 || used != 0 {
				t.Fatalf("accepted=%v images=%d debit=%d", accepted, count, used)
			}
			for _, dir := range []string{"uploads", "thumbs"} {
				err := filepath.WalkDir(filepath.Join(store.DataDir(), dir), func(path string, d os.DirEntry, err error) error {
					if os.IsNotExist(err) {
						return nil
					}
					if err == nil && !d.IsDir() {
						t.Errorf("residual upload: %s", path)
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
