package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTelegramUploadStatusCountsResourceFailuresAcrossEntrypoints(t *testing.T) {
	s, u := protectionStore(t)
	oversize := protectionPNG(t, 4097, 1)
	token, _, err := s.store.CreateAPIToken(u.ID, "offline-fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/app/upload", "/api/v1/upload"} {
		r := protectionMultipart(t, path, oversize)
		if path == "/api/v1/upload" {
			r.Header.Set("Authorization", "Bearer "+token)
		} else {
			cookie := httptest.NewRecorder()
			s.setSessionCookie(cookie, r, u.ID)
			r.AddCookie(cookie.Result().Cookies()[0])
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s: expected resource rejection, got %d: %s", path, w.Code, w.Body.String())
		}
	}
	if _, err := s.HandleBytesUpload(t.Context(), "", "telegram", u, "synthetic.png", oversize, UploadOverrides{}); err == nil {
		t.Fatal("expected Telegram resource rejection")
	}
	s.observeImageUploadFailure(errImageBusy)
	g := s.imageGate()
	g.inflight <- struct{}{}
	g.inflight <- struct{}{}
	g.active <- struct{}{}
	got, err := s.telegramUploadStatus(t.Context())
	if err != nil || got.Mode != "eco" || got.RejectedLimits != 3 || got.RejectedBusy != 1 || got.Active != 1 || got.Waiting != 1 {
		t.Fatalf("status=%+v err=%v", got, err)
	}
}

func TestUploadRejectionWindowExpiresAndIgnoresUnrelatedErrors(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var r uploadRejections
	r.record(now.Add(-time.Hour), http.StatusRequestEntityTooLarge)
	r.record(now.Add(-59*time.Minute), http.StatusRequestEntityTooLarge)
	r.record(now, http.StatusBadRequest)
	r.record(now, http.StatusServiceUnavailable)
	if limits, busy := r.recent(now); limits != 1 || busy != 1 {
		t.Fatalf("limits=%d busy=%d", limits, busy)
	}
	if limits, busy := r.recent(now.Add(time.Hour)); limits != 0 || busy != 0 {
		t.Fatalf("expired limits=%d busy=%d", limits, busy)
	}
}
