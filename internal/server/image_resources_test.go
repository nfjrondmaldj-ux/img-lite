package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/tgbot"
)

const resourceURL = "/api/app/admin/image-resources"

type resourceReadHook struct {
	io.Reader
	once       sync.Once
	beforeRead func()
}

func (r *resourceReadHook) Read(b []byte) (int, error) {
	r.once.Do(r.beforeRead)
	return r.Reader.Read(b)
}

func TestImageResourceSaveRechecksCurrentAdmin(t *testing.T) {
	for _, revocation := range []struct{ name, role, status string }{
		{"disable", "admin", "disabled"}, {"demote", "user", "active"},
	} {
		t.Run(revocation.name, func(t *testing.T) {
			s, admin := protectionStore(t)
			cfg := s.store.GetSettings()
			cfg.ImageResources = eco
			if err := saveFixtureSettings(t, s.store, cfg); err != nil {
				t.Fatal(err)
			}
			other, err := db.NewStore(s.store.DataDir())
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			payload, err := json.Marshal(map[string]any{"config": balanced, "revision": resourceRevision(eco)})
			if err != nil {
				t.Fatal(err)
			}
			var called bool
			var updateErr error
			body := &resourceReadHook{Reader: bytes.NewReader(payload), beforeRead: func() {
				called = true
				updateErr = other.AdminUpdateUser(admin.ID, revocation.role, revocation.status, 1<<20, true, "")
			}}
			r := httptest.NewRequest(http.MethodPut, resourceURL, body)
			c := httptest.NewRecorder()
			s.setSessionCookie(c, r, admin.ID)
			r.AddCookie(c.Result().Cookies()[0])
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if !called || updateErr != nil {
				t.Fatalf("fixture update did not run: %v", updateErr)
			}
			if w.Code != http.StatusForbidden || s.store.GetSettings().ImageResources != eco {
				t.Fatalf("save after administrator change: HTTP %d, original configuration retained=%t", w.Code, s.store.GetSettings().ImageResources == eco)
			}
		})
	}
}

func resourceCall(t *testing.T, s *Server, id int64, method, path string, body any, status int) map[string]any {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if id != 0 {
		c := httptest.NewRecorder()
		s.setSessionCookie(c, r, id)
		r.AddCookie(c.Result().Cookies()[0])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d", method, path, w.Code, status)
	}
	if status != 200 {
		return nil
	}
	var resp struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("cacheable response")
	}
	return resp.Data
}

func TestLegacyUploadLimitsPartialSave(t *testing.T) {
	s, u := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	cfg := s.store.GetSettings()
	cfg.MaxUploadSizeMB, cfg.GuestMaxUploadMB = 500, 500
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/admin/settings"
	resourceCall(t, s, u.ID, "PUT", path, map[string]any{"site_name": "fresh"}, 200)
	if got := s.store.GetSettings(); got.SiteName != "fresh" || got.MaxUploadSizeMB != 100 || got.GuestMaxUploadMB != 100 {
		t.Fatal("legacy limits not normalized on partial save")
	}
	for _, key := range []string{"max_upload_size_mb", "guest_max_upload_mb"} {
		resourceCall(t, s, u.ID, "PUT", path, map[string]any{key: 500}, 400)
	}
}

func TestInvalidImageResourceRecovery(t *testing.T) {
	s, u := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.ImageResources = eco
	cfg.ImageResources.Mode = "invalid"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	data := resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200)
	if data["invalid"] != true || data["revision"] != resourceRevision(cfg.ImageResources) || data["config"].(map[string]any)["mode"] != "eco" {
		t.Fatal("missing recovery snapshot or original revision")
	}
	body := map[string]any{"config": data["config"], "revision": resourceRevision(eco)}
	resourceCall(t, s, u.ID, "PUT", resourceURL, body, 409)
	if _, err := s.admitImage(t.Context()); !errors.Is(err, errImageBusy) {
		t.Fatalf("invalid configuration admitted upload: %v", err)
	}
	body["revision"] = data["revision"]
	saved := resourceCall(t, s, u.ID, "PUT", resourceURL, body, 200)
	if saved["invalid"] == true || saved["revision"] != resourceRevision(eco) || s.store.GetSettings().ImageResources != eco {
		t.Fatal("eco recovery failed")
	}
	release, err := s.admitImage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestPersistedImageResourceTypeRecovery(t *testing.T) {
	for _, bad := range []string{`"legacy"`, `{"max_pixels": "unknown <value>"}`, `null`, `{}`} {
		t.Run(bad, func(t *testing.T) {
			s, u := protectionStore(t)
			s.tgBot = &tgbot.Manager{}
			no := false
			img, err := s.HandleBytesUpload(t.Context(), "https://site.example", "telegram", u, "old.png", protectionPNG(t, 32, 32), UploadOverrides{ConvertWebP: &no, Visibility: "public"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.store.DB().Exec(`INSERT INTO settings (k,v,updated_at) VALUES ('system',?,0)`, `{"site_name":"Existing","image_resources":`+bad+`}`)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := s.store.ReadSettings()
			if err != nil || cfg.SiteName != "Existing" {
				t.Fatalf("resource field prevented reading site settings: %q, %v", cfg.SiteName, err)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/i/"+img.StoredPath, nil))
			if w.Code != http.StatusOK || w.Body.Len() == 0 {
				t.Fatalf("existing image unavailable: HTTP %d", w.Code)
			}
			data := resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200)
			if data["invalid"] != true || data["config"].(map[string]any)["mode"] != "eco" {
				t.Fatalf("missing recovery draft: %v", data)
			}
			resourceCall(t, s, u.ID, "PUT", "/api/app/admin/settings", map[string]any{"site_name": "Changed"}, 200)
			var raw string
			var stored map[string]json.RawMessage
			if err := s.store.DB().QueryRow(`SELECT v FROM settings WHERE k = 'system'`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(raw), &stored); err != nil || string(stored["image_resources"]) != bad || string(stored["site_name"]) != `"Changed"` {
				t.Fatalf("unrelated save did not retain the stored resource value: %v", err)
			}
			if revision := resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200)["revision"]; revision != data["revision"] {
				t.Fatal("unrelated save changed the repair revision")
			}
			if _, err := s.admitImage(t.Context()); !errors.Is(err, errImageBusy) {
				t.Fatalf("invalid resources did not pause uploads: %v", err)
			}
			body := map[string]any{"config": data["config"], "revision": resourceRevision(eco)}
			resourceCall(t, s, u.ID, "PUT", resourceURL, body, 409)
			body["revision"] = data["revision"]
			other := strings.Replace(raw, `"image_resources":`+bad, `"image_resources":false`, 1)
			if _, err := s.store.DB().Exec(`UPDATE settings SET v=? WHERE k='system'`, other); err != nil {
				t.Fatal(err)
			}
			resourceCall(t, s, u.ID, "PUT", resourceURL, body, 409)
			body["revision"] = resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200)["revision"]
			resourceCall(t, s, u.ID, "PUT", resourceURL, body, 200)
			release, err := s.admitImage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			release()
		})
	}
}

func TestImageResourceConfig(t *testing.T) {
	s, u := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	v, err := s.store.CreateUser("viewer", "view@example.invalid", "", "user", 1<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	get := func() map[string]any { return resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200) }
	data := get()
	cfg := data["config"].(map[string]any)
	rev := data["revision"]
	if cfg["max_pixels"] != 8e6 || cfg["memory_mib"] != 320.0 || cfg["mode"] != "eco" || cfg["max_side"] != 4096.0 || rev == nil {
		t.Fatalf("upgrade changed defaults: %+v", cfg)
	}
	body := map[string]any{"config": cfg, "revision": rev}
	resourceCall(t, s, v.ID, "GET", resourceURL, nil, 403)
	resourceCall(t, s, v.ID, "PUT", resourceURL, body, 403)
	cfg["max_pixels"] = 16e6
	resourceCall(t, s, u.ID, "PUT", resourceURL, body, 400)
	cfg["mode"] = "custom"
	cfg["max_pixels"] = 512.0
	cfg["queue_size"] = 0.0
	for key, bad := range map[string]any{"mode": "high", "max_pixels": 40000000, "memory_mib": 999999, "max_side": 8193, "queue_size": 3, "wait_seconds": 0} {
		orig := cfg[key]
		cfg[key] = bad
		resourceCall(t, s, u.ID, "PUT", resourceURL, body, 400)
		cfg[key] = orig
	}
	saved := resourceCall(t, s, u.ID, "PUT", resourceURL, body, 200)
	if saved["revision"] == rev {
		t.Fatal("revision unchanged")
	}
	resourceCall(t, s, u.ID, "PUT", resourceURL, body, 409)
	resourceCall(t, s, u.ID, "PUT", "/api/app/admin/settings", map[string]any{"site_name": "fresh", "image_resources": map[string]any{"mode": "eco"}}, 200)
	if get()["revision"] != saved["revision"] || s.store.GetSettings().SiteName != "fresh" {
		t.Fatal("settings overwrote resources")
	}
	resourceCall(t, s, u.ID, "PUT", "/api/app/admin/settings", map[string]any{"max_upload_size_mb": 500}, 400)
	_, err = s.HandleBytesUpload(t.Context(), "", "telegram", u, "example.png", protectionPNG(t, 32, 32), UploadOverrides{})
	if !errors.Is(err, imaging.ErrImageLimit) {
		t.Fatalf("TG ignored settings: %v", err)
	}
	for _, path := range []string{"/api/app/upload", "/api/v1/upload"} {
		r := protectionMultipart(t, path, protectionPNG(t, 32, 32))
		c := httptest.NewRecorder()
		s.setSessionCookie(c, r, u.ID)
		r.AddCookie(c.Result().Cookies()[0])
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 413 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if s.store.GetStats(u).UserImages != 0 {
		t.Fatal("rejected upload committed")
	}
	release, err := s.admitImage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err = s.HandleBytesUpload(ctx, "", "telegram", u, "small.png", protectionPNG(t, 10, 10), UploadOverrides{}); !errors.Is(err, errImageBusy) {
		t.Fatalf("queue disabled: %v", err)
	}
}

func TestImageResourceQueueStatus(t *testing.T) {
	s, u := protectionStore(t)
	h := s.Handler()
	const key = "0123456789abcdef0123456789abcdef"
	const path = "/api/app/upload-status/" + key
	status := func(uid int64) any { return resourceCall(t, s, uid, "GET", path, nil, http.StatusOK)["state"] }
	if status(u.ID) != "unknown" {
		t.Fatal("unexpected state")
	}
	release, err := s.admitImage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	im := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	rng := rand.NewPCG(1, 2)
	for i := range im.Pix {
		im.Pix[i] = byte(rng.Uint64())
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatal(err)
	}
	r := protectionMultipart(t, "/api/app/upload", buf.Bytes()).WithContext(ctx)
	r.Header.Set("X-Upload-Id", key)
	c := httptest.NewRecorder()
	s.setSessionCookie(c, r, u.ID)
	r.AddCookie(c.Result().Cookies()[0])
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(httptest.NewRecorder(), r) }()
	deadline := time.Now().Add(time.Second)
	for status(u.ID) != "waiting" {
		if time.Now().After(deadline) {
			t.Fatal("missing waiting state")
		}
		time.Sleep(time.Millisecond)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 1 {
		t.Fatalf("missing temporary file %v %v", files, err)
	}
	stats := resourceCall(t, s, u.ID, "GET", resourceURL, nil, 200)
	if stats["waiting"] != 1.0 || stats["active"] != 1.0 || status(0) != "unknown" {
		t.Fatal("wrong counters or leaked status")
	}
	cancel()
	<-done
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatalf("temporary files leaked %v %v", files, err)
	}
	if status(u.ID) != "unknown" || s.store.GetStats(u).UserImages != 0 {
		t.Fatal("cancel did not clean up")
	}
}
