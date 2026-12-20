package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"img-lite/internal/model"
)

func deliveryFixture(t *testing.T) (*Server, *model.Image, *http.Cookie) {
	t.Helper()
	s, _ := protectionStore(t)
	u, err := s.store.CreateUser("owner", "owner@example.invalid", "", "user", 1<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	album, err := s.store.CreateAlbum(u.ID, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.store.GetDefaultStrategy(false)
	if err != nil {
		t.Fatal(err)
	}
	img := &model.Image{Key: "sample", StoredPath: "sample.png", MimeType: "image/png", MD5: "abc", Visibility: "public", UserID: u.ID, AlbumID: album.ID, StrategyID: st.ID}
	if err := s.store.InsertImage(img); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{"uploads/sample.png": "original", "thumbs/sample.webp": "thumbnail"} {
		name := filepath.Join(s.store.DataDir(), path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	s.setSessionCookie(w, httptest.NewRequest("GET", "/", nil), u.ID)
	return s, img, w.Result().Cookies()[0]
}

func deliveryRequest(h http.Handler, method, path, tag, ref string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if tag != "" {
		r.Header.Set("If-None-Match", tag)
	}
	if ref != "" {
		r.Header.Set("Referer", ref)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkDelivery(t *testing.T, w *httptest.ResponseRecorder, status int, cache, tag string) {
	t.Helper()
	h := w.Result().Header
	if w.Code != status || h.Get("Cache-Control") != cache || h.Get("ETag") != tag {
		t.Errorf("got %d cache=%q etag=%q, want %d %q %q", w.Code, h.Get("Cache-Control"), h.Get("ETag"), status, cache, tag)
	}
	if status == 304 && w.Body.Len() != 0 {
		t.Error("304 sent a body")
	}
}

const (
	revalidate = "public, no-cache, must-revalidate"
	noStore    = "private, no-store"
)

func TestDeliveryRevalidation(t *testing.T) {
	s, img, owner := deliveryFixture(t)
	h := s.Handler()
	tags := map[string]string{"/i/sample.png": `"abc"`, "/t/sample.webp": `"th-abc"`}
	for path, tag := range tags {
		w := deliveryRequest(h, "GET", path, "", "")
		checkDelivery(t, w, 200, revalidate, tag)
		if w.Body.Len() == 0 {
			t.Fatal("empty warm response", path)
		}
		for _, method := range []string{"GET", "HEAD"} {
			checkDelivery(t, deliveryRequest(h, method, path, tag, ""), 304, revalidate, tag)
		}
	}
	private := "private"
	if err := s.store.BatchUpdateImages([]string{img.Key}, img.UserID, false, nil, &private); err != nil {
		t.Fatal(err)
	}
	for path, tag := range tags {
		for _, method := range []string{"GET", "HEAD"} {
			for _, match := range []string{"", tag} {
				checkDelivery(t, deliveryRequest(h, method, path, match, ""), 403, noStore, "")
			}
		}
		checkDelivery(t, deliveryRequest(h, "GET", path, "", "", owner), 200, noStore, tag)
		checkDelivery(t, deliveryRequest(h, "GET", path, tag, "", owner), 304, noStore, tag)
	}
	// Leave both files in place: the database deletion alone must revoke delivery.
	if _, err := s.store.PopImagesForDelete([]string{img.Key}, img.UserID, false); err != nil {
		t.Fatal(err)
	}
	for path, tag := range tags {
		checkDelivery(t, deliveryRequest(h, "GET", path, "", ""), 404, noStore, "")
		checkDelivery(t, deliveryRequest(h, "HEAD", path, tag, "", owner), 404, noStore, "")
	}
}

func TestDeliveryHotlinkAndFallback(t *testing.T) {
	s, img, owner := deliveryFixture(t)
	cfg := s.store.GetSettings()
	cfg.HotlinkMode = "whitelist"
	cfg.HotlinkDomains = "allowed.test"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	const allowed = "https://allowed.test/"
	check := func(path, tag, data string) {
		t.Helper()
		w := deliveryRequest(h, "GET", path, "", allowed)
		checkDelivery(t, w, 200, revalidate, tag)
		if w.Body.String() != data {
			t.Errorf("%s: got %q, want %q", path, w.Body.String(), data)
		}
		hit := deliveryRequest(h, "HEAD", path, tag, allowed)
		checkDelivery(t, hit, 304, revalidate, tag)
		denied := deliveryRequest(h, "GET", path, tag, "https://blocked.test/")
		checkDelivery(t, denied, 403, noStore, "")
		for _, res := range []*httptest.ResponseRecorder{w, hit, denied} {
			if res.Result().Header.Get("Vary") != "Referer" {
				t.Errorf("%s %d: missing Vary: Referer", path, res.Code)
			}
		}
	}
	check("/i/sample.png", `"abc"`, "original")
	const thumb = "/t/sample.webp"
	check(thumb, `"th-abc"`, "thumbnail")
	if err := os.Remove(filepath.Join(s.store.DataDir(), "thumbs/sample.webp")); err != nil {
		t.Fatal(err)
	}
	check(thumb, `"abc"`, "original")
	checkDelivery(t, deliveryRequest(h, "GET", thumb, `"th-abc"`, allowed), 200, revalidate, `"abc"`)
	private := "private"
	if err := s.store.BatchUpdateImages([]string{img.Key}, img.UserID, false, nil, &private); err != nil {
		t.Fatal(err)
	}
	checkDelivery(t, deliveryRequest(h, "GET", thumb, `"abc"`, allowed), 403, noStore, "")
	checkDelivery(t, deliveryRequest(h, "GET", thumb, "", allowed, owner), 200, noStore, `"abc"`)
}
