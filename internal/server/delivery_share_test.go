package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"golang.org/x/crypto/bcrypt"
)

func TestDeliveryShareNoStore(t *testing.T) {
	s, img, owner := deliveryFixture(t)
	s.webFS = fstest.MapFS{"index.html": {Data: []byte("app")}}
	h := s.Handler()
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	sh, err := s.store.CreateAlbumShare(img.AlbumID, img.UserID, string(hash), 0)
	if err != nil {
		t.Fatal(err)
	}
	api := "/api/public/shares/" + sh.Code
	checkDelivery(t, deliveryRequest(h, "GET", "/s/"+sh.Code, "", ""), 200, noStore, "")
	checkDelivery(t, deliveryRequest(h, "GET", "/api/app/shares", "", "", owner), 200, noStore, "")
	checkDelivery(t, deliveryRequest(h, "GET", api, "", ""), 200, noStore, "")
	checkDelivery(t, deliveryRequest(h, "POST", api+"/unlock", "", ""), 401, noStore, "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", api+"/unlock", strings.NewReader(`{"password":"fixture"}`)))
	checkDelivery(t, w, 200, noStore, "")
	checkDelivery(t, deliveryRequest(h, "GET", api, "", "", w.Result().Cookies()...), 200, noStore, "")
	if err := s.store.DeleteAlbumShare(sh.ID, img.UserID, false); err != nil {
		t.Fatal(err)
	}
	checkDelivery(t, deliveryRequest(h, "GET", api, "", "", w.Result().Cookies()...), 404, noStore, "")
}

func TestDeliveryShareRevocation(t *testing.T) {
	s, img, owner := deliveryFixture(t)
	h := s.Handler()
	private := "private"
	if err := s.store.BatchUpdateImages([]string{img.Key}, img.UserID, false, nil, &private); err != nil {
		t.Fatal(err)
	}
	// An independently public image in the same album must remain public.
	public := *img
	public.Key, public.StoredPath = "public", "public.png"
	if err := s.store.InsertImage(&public); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.store.DataDir(), "uploads/public.png"), []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	share := func() (int64, *http.Cookie) {
		t.Helper()
		sh, err := s.store.CreateAlbumShare(img.AlbumID, img.UserID, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		w := deliveryRequest(h, "GET", "/api/public/shares/"+sh.Code, "", "")
		cookies := w.Result().Cookies()
		if w.Code != 200 || len(cookies) != 1 {
			t.Fatalf("share unlock: %d %s", w.Code, w.Body.String())
		}
		return sh.ID, cookies[0]
	}
	firstID, first := share()
	secondID, second := share()
	tags := map[string]string{"/i/sample.png": `"abc"`, "/t/sample.webp": `"th-abc"`}
	for path, tag := range tags {
		checkDelivery(t, deliveryRequest(h, "GET", path, "", "", first), 200, noStore, tag)
	}
	renamed := *first
	renamed.Name = second.Name
	checkDelivery(t, deliveryRequest(h, "GET", "/i/sample.png", "", "", &renamed), 403, noStore, "")
	w := deliveryRequest(h, "DELETE", fmt.Sprintf("/api/app/shares/%d", firstID), "", "", owner)
	if w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	for path, tag := range tags {
		checkDelivery(t, deliveryRequest(h, "GET", path, "", "", first), 403, noStore, "")
		checkDelivery(t, deliveryRequest(h, "HEAD", path, tag, "", first), 403, noStore, "")
		checkDelivery(t, deliveryRequest(h, "GET", path, "", "", first, second), 200, noStore, tag)
		checkDelivery(t, deliveryRequest(h, "GET", path, tag, "", owner), 304, noStore, tag)
	}
	checkDelivery(t, deliveryRequest(h, "GET", "/i/public.png", "", ""), 200, revalidate, `"abc"`)
	// Expire the second link without waiting for its signed cookie to expire.
	if _, err := s.store.DB().Exec(`UPDATE album_shares SET expires_at = 1 WHERE id = ?`, secondID); err != nil {
		t.Fatal(err)
	}
	for path, tag := range tags {
		checkDelivery(t, deliveryRequest(h, "GET", path, tag, "", first, second), 403, noStore, "")
	}
}
