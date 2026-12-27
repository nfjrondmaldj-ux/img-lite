package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
)

func reviewFixture(t *testing.T, minute, day int, fn http.HandlerFunc) (*Server, string) {
	t.Helper()
	s, store := newFetchTestServer(t)
	cfg := model.DefaultSettings()
	cfg.URLFetchPolicy = "all"
	cfg.AllowGuestUpload = true
	cfg.CaptchaOnGuestUpload = false
	cfg.GuestPerMinLimit = minute
	cfg.GuestPerDayLimit = day
	if err := saveFixtureSettings(t, store, cfg); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	s.remoteIPAllowed = func(ip netip.Addr) bool { return ip.IsLoopback() }
	return s, ts.URL
}

func reviewPost(s *Server, target, ip string, u *model.User) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/app/upload-url", strings.NewReader(fmt.Sprintf(`{"url":%q}`, target)))
	r.RemoteAddr = ip + ":4321"
	if u != nil {
		r.AddCookie(&http.Cookie{Name: "imglite_sess", Value: s.signPayload(fmt.Sprintf("uid:%d:%d", u.ID, time.Now().Add(time.Hour).Unix()))})
	}
	w := httptest.NewRecorder()
	s.handleAppUploadURL(w, r)
	return w
}

func TestReviewRedirect(t *testing.T) {
	var root string
	s, base := reviewFixture(t, 1, 1, func(w http.ResponseWriter, r *http.Request) {
		want := ""
		if strings.HasPrefix(r.URL.Path, "/cover") {
			want = root + "/"
		}
		if r.Referer() != want {
			t.Errorf("%s: ref=%q want %q", r.URL.Path, r.Referer(), want)
		}
		switch r.URL.Path {
		case "/direct":
			http.Redirect(w, r, "/middle?private=1", 302)
		case "/middle":
			http.Redirect(w, r, "/page?private=2", 302)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<meta property="og:image" content="/cover?private=3">`)
		case "/cover":
			http.Redirect(w, r, "/cover-end", 302)
		default:
			fmt.Fprint(w, "GIF89a")
		}
	})
	root = base
	f, err := s.fetchRemoteImage(t.Context(), base+"/direct?private=0", 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	c := s.remoteHTTPClient(nil)
	a, _ := http.NewRequest("GET", "https://example.test/a", nil)
	a.Header.Set("Referer", "https://page.test/")
	b, _ := http.NewRequest("GET", "http://example.test/b", nil)
	b.Header.Set("Referer", a.URL.String())
	d, _ := http.NewRequest("GET", "https://example.test/c", nil)
	d.Header.Set("Referer", b.URL.String())
	if c.CheckRedirect(b, []*http.Request{a}) != nil || b.Referer() != "" || c.CheckRedirect(d, []*http.Request{a, b}) != nil || d.Referer() != "" {
		t.Error("downgrade restored Referer")
	}
}

func TestReviewHTML(t *testing.T) {
	base, _ := url.Parse("https://a.test/")
	for _, prefix := range []string{"İİİİİ", "ȺȺȺȺȺ", "\xff\xff\xff"} {
		if v := extractHTMLCoverImage([]byte(prefix+`<MeTa property="og:image" content="/Case.png">`), base); v != "https://a.test/Case.png" {
			t.Errorf("%q: %q", prefix, v)
		}
	}
	var covers atomic.Int32
	s, root := reviewFixture(t, 1, 1, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cover" {
			covers.Add(1)
			fmt.Fprint(w, "GIF89a")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		data := `<meta property="og:image" content="/cover">`
		switch r.URL.Path {
		case "/long":
			data += strings.Repeat("x", 5000)
		case "/cap":
			data += strings.Repeat("x", remoteFetchMaxHTML)
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)+1))
		fmt.Fprint(w, data)
	})
	for _, p := range []string{"/short", "/long", "/cap"} {
		f, err := s.fetchRemoteImage(t.Context(), root+p, 1024, nil)
		f.Close()
		if p == "/cap" {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, errURLFetchFailed) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if covers.Load() != 1 {
		t.Errorf("covers=%d", covers.Load())
	}
}

func TestReviewGuest(t *testing.T) {
	const ip = "192.0.2.1"
	for _, limits := range [][2]int{{1, 0}, {0, 1}} {
		var hits atomic.Int32
		s, root := reviewFixture(t, limits[0], limits[1], func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(502) })
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { reviewPost(s, root, ip, nil) })
		}
		wg.Wait()
		reviewPost(s, root, ip, nil)
		reviewPost(s, root, "192.0.2.2", nil)
		if hits.Load() != 2 {
			t.Errorf("limits %v: hits=%d", limits, hits.Load())
		}
		if err := s.checkGuestLimit(ip, s.store.GetSettings()); err != nil {
			t.Fatal("failed fetch charged ordinary upload", err)
		}
		if _, err := s.store.DB().Exec(`DROP TABLE images`); err != nil {
			t.Fatal(err)
		}
		if s.checkGuestLimit(ip, s.store.GetSettings()) == nil {
			t.Error("count error allowed")
		}
		before := hits.Load()
		reviewPost(s, root, "192.0.2.3", nil)
		if hits.Load() != before {
			t.Error("DB failure allowed fetch")
		}
	}
}

func TestReviewGuestSuccess(t *testing.T) {
	data := testPNGBytes(t, 16, 16)
	var hits atomic.Int32
	s, root := reviewFixture(t, 2, 2, func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.Write(data) })
	for range 2 {
		if w := reviewPost(s, root, "192.0.2.1", nil); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	reviewPost(s, root, "192.0.2.1", nil)
	if hits.Load() != 2 {
		t.Fatal(hits.Load())
	}
}

func TestReviewQuota(t *testing.T) {
	var hits atomic.Int32
	s, root := reviewFixture(t, 1, 1, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "GIF89a"+strings.Repeat("x", 100))
	})
	u, err := s.store.CreateUser("alice", "alice@example.test", "unused", "user", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, used := range []int{80, 100} {
		if _, err := s.store.DB().Exec(`UPDATE users SET quota_bytes=100,used_bytes=? WHERE id=?`, used, u.ID); err != nil {
			t.Fatal(err)
		}
		w := reviewPost(s, root, "192.0.2.4", u)
		_, err = s.handleTelegramURLFetch(context.Background(), db.TGAccount{}, u, root, 0, false)
		if used == 80 && (w.Code != 413 || !errors.Is(err, imaging.ErrImageLimit)) {
			t.Errorf("remaining limit: web=%d %s tg=%v", w.Code, w.Body.String(), err)
		}
		if used == 100 && (w.Code == 200 || err == nil || hits.Load() != 2) {
			t.Errorf("full: web=%d tg=%v hits=%d", w.Code, err, hits.Load())
		}
	}
}
