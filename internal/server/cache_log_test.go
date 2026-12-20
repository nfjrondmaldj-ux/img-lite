package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCacheCleanupLog(t *testing.T) {
	s, u := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.SiteURL = "https://site.example"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	no := false
	img, err := s.HandleBytesUpload(t.Context(), cfg.SiteURL, "telegram", u, "test.png", protectionPNG(t, 32, 32), UploadOverrides{ConvertWebP: &no, Visibility: "public"})
	if err != nil {
		t.Fatal(err)
	}
	al, err := s.store.CreateAlbum(u.ID, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	sh, err := s.store.CreateAlbumShare(al.ID, u.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	session := httptest.NewRecorder()
	s.setSessionCookie(session, httptest.NewRequest("GET", "/", nil), u.ID)
	call := func(method, path, body string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(session.Result().Cookies()[0])
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s %d", path, w.Code)
		}
	}
	call("PATCH", "/api/app/images/batch", `{"keys":["`+img.Key+`"],"visibility":"private"}`)
	call("DELETE", "/api/app/shares/"+strconv.FormatInt(sh.ID, 10), "")
	if n, err := s.DeleteImagesAndFiles(t.Context(), []string{img.Key}, u); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	path := filepath.Join(s.store.DataDir(), "cache-purge.jsonl")
	buf, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("unsafe log permissions")
	}
	lines := strings.Split(strings.TrimSpace(string(buf)), "\n")
	if len(lines) != 3 {
		t.Fatal("expected private/share/delete events")
	}
	for i, what := range []string{"private", "share", "delete"} {
		var v struct {
			Reason string
			URLs   []string
		}
		if json.Unmarshal([]byte(lines[i]), &v) != nil || v.Reason != what {
			t.Fatal(what)
		}
		got := strings.Join(v.URLs, " ")
		if what == "share" {
			if !strings.Contains(got, "/s/"+sh.Code) || strings.Contains(got, "/i/") {
				t.Fatal("unexpected share purge")
			}
		} else if !strings.Contains(got, cfg.SiteURL+"/i/"+img.StoredPath) || !strings.Contains(got, "/t/"+img.Key+".webp") {
			t.Fatal("incomplete purge")
		}
	}
}
