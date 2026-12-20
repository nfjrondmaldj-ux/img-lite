package server

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func protectionStore(t *testing.T) (*Server, *model.User) {
	t.Helper()
	store, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureDefaultStrategy(); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser("fixture", "fixture@example.invalid", "", "admin", 1<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{store: store}, u
}

func protectionPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func protectionMultipart(t *testing.T, dest string, raw []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	f, err := m.CreateFormFile("file", "synthetic.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, dest, &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return r
}

func TestAdminRejectsInvalidWatermark(t *testing.T) {
	s, u := protectionStore(t)
	path := filepath.Join(s.store.DataDir(), "watermark.png")
	initial := protectionPNG(t, 10, 10)
	for i, fixture := range [][]byte{initial, []byte("not PNG")} {
		r := protectionMultipart(t, "/api/app/admin/watermark-logo", fixture)
		cookie := httptest.NewRecorder()
		s.setSessionCookie(cookie, r, u.ID)
		r.AddCookie(cookie.Result().Cookies()[0])
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		want := []int{http.StatusOK, http.StatusBadRequest}[i]
		if w.Code != want {
			t.Fatalf("fixture %d: status %d want %d: %s", i, w.Code, want, w.Body.String())
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, initial) {
			t.Fatalf("stored watermark unexpectedly changed: %v", err)
		}
	}
}

func TestWebPTimeoutLeavesNoFilesOrQuota(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("executable shell test double runs on Linux")
	}
	s, u := protectionStore(t)
	bin, temp := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("TMPDIR", temp)
	// A finite stand-in, never a real external service. Leaves time for the
	// request deadline to expire while the subprocess is running.
	if err := os.WriteFile(filepath.Join(bin, "cwebp"), []byte("#!/bin/sh\nexec /bin/sleep 0.8\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := s.HandleBytesUpload(ctx, "http://example.invalid", "telegram", u, "image.png", protectionPNG(t, 32, 32), UploadOverrides{})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "WebP") {
		t.Fatalf("expected classified WebP deadline error, got %v", err)
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary files left after timeout: %v, %v", entries, err)
	}
	u, err = s.store.GetUserByID(u.ID)
	if err != nil || u.UsedBytes != 0 || s.store.GetStats(u).UserImages != 0 {
		t.Fatalf("failed upload was counted: %v", err)
	}
}

func TestUploadProtectionBeforeQRWithNoQuotaDebit(t *testing.T) {
	s, _ := protectionStore(t)
	u, err := s.store.CreateUser("limited", "limited@example.invalid", "", "user", 1<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	oversize := protectionPNG(t, 4097, 1)
	for _, scope := range []string{"off", "non_admin"} {
		cfg := s.store.GetSettings()
		cfg.BlockQRCodeScope = scope
		if err := saveFixtureSettings(t, s.store, cfg); err != nil {
			t.Fatal(err)
		}
		for _, dest := range []string{"/api/app/upload", "/api/v1/upload"} {
			for _, tc := range []struct {
				raw  []byte
				code int
			}{
				{oversize, http.StatusRequestEntityTooLarge},
				{[]byte("not an image"), http.StatusBadRequest},
			} {
				r := protectionMultipart(t, dest, tc.raw)
				cookie := httptest.NewRecorder()
				s.setSessionCookie(cookie, r, u.ID)
				r.AddCookie(cookie.Result().Cookies()[0])
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				if w.Code != tc.code {
					t.Fatalf("scope=%s %s: status %d want %d: %s", scope, dest, w.Code, tc.code, w.Body.String())
				}
			}
		}
		if _, err := s.HandleBytesUpload(t.Context(), "http://example.invalid", "telegram", u, "over.png", oversize, UploadOverrides{}); err == nil || !strings.Contains(err.Error(), "图片超过资源上限") {
			t.Fatalf("bot callback upload must share resource rejection: %v", err)
		}
	}
	got, err := s.store.GetUserByID(u.ID)
	if err != nil || got.UsedBytes != 0 || s.store.GetStats(got).UserImages != 0 {
		t.Fatalf("rejected uploads changed quota or records: %v", err)
	}
	if img, err := s.HandleBytesUpload(t.Context(), "http://example.invalid", "telegram", got, "accepted.png", protectionPNG(t, 32, 32), UploadOverrides{}); err != nil || img.Key == "" {
		t.Fatalf("simulated bot upload after rejection: %v", err)
	}
}

func TestUploadQueueRejectsExcessAndRecovers(t *testing.T) {
	s, u := protectionStore(t)
	t.Setenv("PATH", t.TempDir())
	image := protectionPNG(t, 32, 32)
	entered, release := make(chan struct{}, 5), make(chan struct{})
	responses := make(chan int, 5)
	var wg sync.WaitGroup
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer func() { unblock(); wg.Wait() }()
	request := func(block bool) int {
		r := protectionMultipart(t, "/api/app/upload", image)
		cookie := httptest.NewRecorder()
		s.setSessionCookie(cookie, r, u.ID)
		r.AddCookie(cookie.Result().Cookies()[0])
		if block {
			r.Body = &heldUploadBody{ReadCloser: r.Body, entered: entered, release: release}
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	launch := func() {
		wg.Add(1)
		go func() { defer wg.Done(); responses <- request(true) }()
	}
	launch()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first upload never entered")
	}
	for range 4 {
		launch()
	}
	select {
	case status := <-responses:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("full queue: HTTP %d", status)
		}
	case <-time.After(time.Second):
		t.Fatal("full queue did not reject promptly")
	}
	unblock()
	wg.Wait()
	if status := request(false); status != http.StatusOK {
		t.Fatalf("service did not recover: HTTP %d", status)
	}
}

func TestSlowMultipartDoesNotBlockDecode(t *testing.T) {
	s, u := protectionStore(t)
	raw := protectionPNG(t, 16, 16)
	for _, dest := range []string{"/api/app/upload", "/api/v1/upload", "/api/app/admin/watermark-logo"} {
		t.Run(dest, func(t *testing.T) {
			r := protectionMultipart(t, dest, raw)
			cookie := httptest.NewRecorder()
			s.setSessionCookie(cookie, r, u.ID)
			r.AddCookie(cookie.Result().Cookies()[0])
			entered, release := make(chan struct{}, 1), make(chan struct{})
			r.Body = &heldUploadBody{ReadCloser: r.Body, entered: entered, release: release}
			done := make(chan struct{})
			w := httptest.NewRecorder()
			go func() { defer close(done); s.Handler().ServeHTTP(w, r) }()
			defer func() {
				close(release)
				<-done
				if w.Code != http.StatusOK {
					t.Errorf("upload: %d %s", w.Code, w.Body.String())
				}
			}()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("body not read")
			}
			assertBotUpload(t, s, u, raw)
		})
	}
}

func assertBotUpload(t *testing.T, s *Server, u *model.User, raw []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := s.HandleBytesUpload(ctx, "", "telegram", u, "test.png", raw, UploadOverrides{}); err != nil {
		t.Errorf("independent bot upload blocked: %v", err)
	}
}

func TestBlockedStorageDoesNotBlockDecode(t *testing.T) {
	s, u := protectionStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer dav.Close()
	st, err := s.store.SaveStrategy(model.Strategy{Name: "delay", Driver: "webdav", Config: model.StrategyConfig{WebDAVURL: dav.URL}})
	if err != nil {
		t.Fatal(err)
	}
	raw := protectionPNG(t, 16, 16)
	done := make(chan error, 1)
	go func() {
		_, err := s.HandleBytesUpload(t.Context(), "", "telegram", u, "slow.png", raw, UploadOverrides{StrategyID: st.ID})
		done <- err
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Errorf("storage: %v", err)
		}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("PUT not started")
	}
	assertBotUpload(t, s, u, raw)
}

func TestConcurrentUploadQuota(t *testing.T) {
	s, u := protectionStore(t)
	t.Setenv("PATH", t.TempDir())
	raw := protectionPNG(t, 16, 16)
	convert := false
	quota := int64(len(raw))
	if err := s.store.AdminUpdateUser(u.ID, u.Role, u.Status, quota, true, ""); err != nil {
		t.Fatal(err)
	}
	// Both callers hold the same pre-queue user snapshot.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.HandleBytesUpload(t.Context(), "", "telegram", u, "test.png", raw, UploadOverrides{ConvertWebP: &convert})
			results <- err
		}()
	}
	var accepted int
	for range 2 {
		if err := <-results; err == nil {
			accepted++
		} else if !strings.Contains(err.Error(), "配额") {
			t.Fatal(err)
		}
	}
	got, err := s.store.GetUserByID(u.ID)
	if err != nil || accepted != 1 || got.UsedBytes != quota || got.ImageCount != 1 {
		t.Fatalf("accepted=%d used=%d quota=%d count=%d err=%v", accepted, got.UsedBytes, quota, got.ImageCount, err)
	}
	entries, err := os.ReadDir(filepath.Join(s.store.DataDir(), "thumbs"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("thumbs=%d err=%v", len(entries), err)
	}
	if err := s.store.AdminUpdateUser(u.ID, u.Role, u.Status, quota*2, true, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HandleBytesUpload(t.Context(), "", "telegram", got, "test.png", raw, UploadOverrides{ConvertWebP: &convert}); err != nil {
		t.Fatalf("quota increase ignored: %v", err)
	}
}

func TestMultipartLimitStatus(t *testing.T) {
	s, u := protectionStore(t)
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for range 1001 {
		if err := m.WriteField("x", "y"); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{"/api/app/upload", "/api/v1/upload", "/api/app/admin/watermark-logo"} {
		r := httptest.NewRequest(http.MethodPost, dest, bytes.NewReader(body.Bytes()))
		r.Header.Set("Content-Type", m.FormDataContentType())
		cookie := httptest.NewRecorder()
		s.setSessionCookie(cookie, r, u.ID)
		r.AddCookie(cookie.Result().Cookies()[0])
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: too many parts returned %d", dest, w.Code)
		}
	}
}

func TestConcurrentGuestLimit(t *testing.T) {
	s, _ := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.AllowGuestUpload = true
	cfg.GuestPerMinLimit = 1
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	raw := protectionPNG(t, 16, 16)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.HandleBytesUpload(t.Context(), "", "192.0.2.1", nil, "test.png", raw, UploadOverrides{})
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil && !strings.Contains(err.Error(), "频率") {
			t.Errorf("guest upload: %v", err)
		}
	}
	if n := s.store.GuestImageCount(); n != 1 {
		t.Fatalf("guest uploads: %d want 1", n)
	}
}

type uploadDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *uploadDeadlineRecorder) SetReadDeadline(d time.Time) error {
	if !d.IsZero() {
		w.deadline = d
	}
	return nil
}

func TestMultipartReceiveDeadline(t *testing.T) {
	s, u := protectionStore(t)
	for _, dest := range []string{"/api/app/upload", "/api/v1/upload", "/api/app/admin/watermark-logo"} {
		r := protectionMultipart(t, dest, []byte("invalid"))
		cookie := httptest.NewRecorder()
		s.setSessionCookie(cookie, r, u.ID)
		r.AddCookie(cookie.Result().Cookies()[0])
		w := &uploadDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		s.Handler().ServeHTTP(w, r)
		if !w.deadline.After(start) || w.deadline.After(time.Now().Add(time.Minute)) {
			t.Errorf("%s: no bounded read deadline: %v", dest, w.deadline)
		}
	}
}

func TestDecodeQueueCancellation(t *testing.T) {
	s, u := protectionStore(t)
	raw := protectionPNG(t, 16, 16)
	release, err := s.admitImage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.HandleBytesUpload(ctx, "", "telegram", u, "queued.png", raw, UploadOverrides{})
			done <- err
		}()
	}
	gate := s.imageGate()
	deadline := time.Now().Add(time.Second)
	for len(gate.inflight) != 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(gate.inflight) != 3 {
		t.Fatal("queue not filled")
	}
	r := protectionMultipart(t, "/api/app/admin/watermark-logo", raw)
	cookie := httptest.NewRecorder()
	s.setSessionCookie(cookie, r, u.ID)
	r.AddCookie(cookie.Result().Cookies()[0])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("watermark status=%d", w.Code)
	}
	cancel()
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled request: %v", err)
		}
	}
	release()
	if len(gate.inflight) != 0 || len(gate.active) != 0 || s.store.GetStats(u).UserImages != 0 {
		t.Fatal("cancelled uploads leaked slots or records")
	}
	assertBotUpload(t, s, u, raw)
}

func TestUploadCommitChecksQuotaAndRollsBack(t *testing.T) {
	s, u := protectionStore(t)
	img := model.Image{Key: "fixture", UserID: u.ID, StoredPath: "fixture.png", SizeBytes: 10, OriginSizeBytes: 12}
	if err := s.store.InsertImage(&img); err != nil {
		t.Fatal(err)
	}
	if err := s.store.InsertImage(&img); err == nil {
		t.Fatal("duplicate insert succeeded")
	}
	if err := s.store.AdminUpdateUser(u.ID, u.Role, u.Status, 21, true, ""); err != nil {
		t.Fatal(err)
	}
	img.Key = "second"
	img.StoredPath = "second.png"
	if err := s.store.InsertImage(&img); err == nil || !strings.Contains(err.Error(), "配额") {
		t.Fatalf("expected current quota rejection: %v", err)
	}
	got, err := s.store.GetUserByID(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UsedBytes != 10 || got.ImageCount != 1 {
		t.Fatalf("used=%d count=%d", got.UsedBytes, got.ImageCount)
	}
}

type heldUploadBody struct {
	io.ReadCloser
	once    sync.Once
	entered chan<- struct{}
	release <-chan struct{}
}

func (b *heldUploadBody) Read(p []byte) (int, error) {
	b.once.Do(func() { b.entered <- struct{}{}; <-b.release })
	return b.ReadCloser.Read(p)
}
