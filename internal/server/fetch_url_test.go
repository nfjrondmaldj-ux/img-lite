package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
)

func testPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newFetchTestServer(t *testing.T) (*Server, *db.Store) {
	t.Helper()
	store, err := db.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(store, nil), store
}

func TestValidateRemoteURLAndSSRFBlocking(t *testing.T) {
	srv, _ := newFetchTestServer(t)
	blocked := srv.blockedFetchHosts(model.SystemSettings{
		SiteURL:      "https://img.651111.xyz",
		ImageBaseURL: "https://i.651111.xyz",
	}, "panel.example.com")

	rejectInvalid := []string{
		"",
		"ftp://example.com/a.png",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://user:pass@example.com/a.png",
		"https://",
		"http://example.com:99999/a.png",
		"https://example.com/a\n.png",
	}
	for _, raw := range rejectInvalid {
		if _, err := srv.validateRemoteURL(raw, blocked); !errors.Is(err, errURLInvalid) {
			t.Errorf("url=%q: got %v, want errURLInvalid", raw, err)
		}
	}

	rejectBlocked := []string{
		"http://127.0.0.1/a.png",
		"http://[::1]/a.png",
		"http://[::ffff:127.0.0.1]/a.png",
		"http://10.0.0.5/a.png",
		"http://172.16.0.1/a.png",
		"http://192.168.1.10/a.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/a.png",
		"http://localhost/a.png",
		"http://sub.localhost/a.png",
		"http://printer.local/a.png",
		"http://db.internal/a.png",
		"https://img.651111.xyz/i/2026/12/a.png",
		"https://i.651111.xyz/i/2026/12/a.png",
		"https://panel.example.com/i/a.png",
	}
	for _, raw := range rejectBlocked {
		if _, err := srv.validateRemoteURL(raw, blocked); !errors.Is(err, errURLBlocked) {
			t.Errorf("url=%q: got %v, want errURLBlocked", raw, err)
		}
	}

	if _, err := srv.validateRemoteURL("https://example.com/path/to/photo.png", blocked); err != nil {
		t.Fatalf("expected public URL allowed, got %v", err)
	}

	// DNS resolving to private IP must be blocked at dial time.
	srv.remoteLookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	if _, err := srv.fetchRemoteImage(t.Context(), "https://rebind.example.com/pic.png", 1<<20, blocked); !errors.Is(err, errURLBlocked) {
		t.Fatalf("DNS rebinding to loopback must return errURLBlocked, got %v", err)
	}
}

func TestFetchRemoteImageDirectAndHTMLOG(t *testing.T) {
	pngData := testPNGBytes(t, 16, 16)

	var directUA, directRef string
	var coverUA, coverRef string
	var hops int

	var mux = http.NewServeMux()
	mux.HandleFunc("/direct-no-ext", func(w http.ResponseWriter, r *http.Request) {
		directUA = r.Header.Get("User-Agent")
		directRef = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "application/octet-stream") // untrusted Content-Type
		_, _ = w.Write(pngData)
	})
	mux.HandleFunc("/cover.png", func(w http.ResponseWriter, r *http.Request) {
		coverUA = r.Header.Get("User-Agent")
		coverRef = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	})
	mux.HandleFunc("/article", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><html><head><meta property="og:image" content="/cover.png?v=1&amp;size=lg"></head></html>`)
	})
	mux.HandleFunc("/no-og", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<html><head><title>Plain page</title></head><body>no image</body></html>`)
	})
	mux.HandleFunc("/html-loop", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<html><head><meta property="og:image" content="/article"></head></html>`)
	})
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "not an image")
	})
	mux.HandleFunc("/huge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData[:8])
		_, _ = w.Write(bytes.Repeat([]byte{0x01}, 4096))
	})
	mux.HandleFunc("/redir-loop", func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, fmt.Sprintf("/redir-loop?h=%d", hops), http.StatusFound)
	})
	mux.HandleFunc("/redir-private", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	srv, _ := newFetchTestServer(t)
	tsHost, _, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	srv.remoteIPAllowed = func(a netip.Addr) bool {
		return a.Unmap() == netip.MustParseAddr(tsHost)
	}
	blocked := map[string]struct{}{}

	// 1. Direct image without extension or trusted Content-Type; NO Referer sent.
	got, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/direct-no-ext", 1<<20, blocked)
	if err != nil {
		t.Fatalf("direct fetch failed: %v", err)
	}
	got.Close()
	if directUA != remoteFetchUserAgent || directRef != "" {
		t.Fatalf("direct headers: ua=%q ref=%q", directUA, directRef)
	}

	// 2. HTML og:image extraction attaches page origin as Referer.
	got, err = srv.fetchRemoteImage(t.Context(), ts.URL+"/article", 1<<20, blocked)
	if err != nil {
		t.Fatalf("HTML og:image fetch failed: %v", err)
	}
	got.Close()
	if coverUA != remoteFetchUserAgent || coverRef != ts.URL+"/" {
		t.Fatalf("cover headers: ua=%q ref=%q, want ref=%q", coverUA, coverRef, ts.URL+"/")
	}

	// 3. HTML without og:image rejected cleanly.
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/no-og", 1<<20, blocked); !errors.Is(err, errURLNoOGImage) {
		t.Fatalf("no-og got %v, want errURLNoOGImage", err)
	}

	// 4. HTML -> HTML cascade rejected (max 1 HTML hop).
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/html-loop", 1<<20, blocked); !errors.Is(err, errURLNotImage) {
		t.Fatalf("html-loop got %v, want errURLNotImage", err)
	}

	// 5. Non-image plain text rejected.
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/plain", 1<<20, blocked); !errors.Is(err, errURLNotImage) {
		t.Fatalf("plain got %v, want errURLNotImage", err)
	}

	// 6. Oversized image stream aborted with ErrImageLimit.
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/huge", 1024, blocked); !errors.Is(err, imaging.ErrImageLimit) {
		t.Fatalf("huge got %v, want ErrImageLimit", err)
	}

	// 7. Redirect loop capped at 3 hops.
	hops = 0
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/redir-loop", 1<<20, blocked); !errors.Is(err, errURLFetchFailed) {
		t.Fatalf("redir-loop got %v, want errURLFetchFailed", err)
	}
	if hops > remoteFetchMaxHops {
		t.Fatalf("redirect hops=%d exceeded max=%d", hops, remoteFetchMaxHops)
	}

	// 8. Redirect to metadata IP blocked.
	if _, err := srv.fetchRemoteImage(t.Context(), ts.URL+"/redir-private", 1<<20, blocked); !errors.Is(err, errURLBlocked) {
		t.Fatalf("redir-private got %v, want errURLBlocked", err)
	}
}

func TestExtractHTMLCoverImagePriority(t *testing.T) {
	base, _ := url.Parse("https://blog.example.com/posts/1")
	doc := []byte(`
	<meta name="twitter:image" content="/tw.jpg">
	<meta property="og:image" content="/og.jpg">
	<meta property="og:image:secure_url" content="/secure.jpg?a=1&amp;b=2">
	`)
	if got := extractHTMLCoverImage(doc, base); got != "https://blog.example.com/secure.jpg?a=1&b=2" {
		t.Fatalf("got %q", got)
	}
	if got := extractHTMLCoverImage([]byte(`<meta property="og:image" content="javascript:alert(1)">`), base); got != "" {
		t.Fatalf("javascript og:image must be ignored, got %q", got)
	}
}

func TestUploadURLPolicyAndBootstrap(t *testing.T) {
	pngData := testPNGBytes(t, 16, 16)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	}))
	defer ts.Close()

	srv, store := newFetchTestServer(t)
	tsHost, _, _ := net.SplitHostPort(strings.TrimPrefix(ts.URL, "http://"))
	srv.remoteIPAllowed = func(a netip.Addr) bool {
		return a.Unmap() == netip.MustParseAddr(tsHost)
	}

	adm, err := store.CreateUser("admin", "admin@example.test", "unused", "admin", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	usr, err := store.CreateUser("alice", "alice@example.test", "unused", "user", 10<<20, false)
	if err != nil {
		t.Fatal(err)
	}

	handler := srv.Handler()
	reqWithUser := func(method, path, body string, u *model.User) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if u != nil {
			exp := time.Now().Add(time.Hour).Unix()
			req.AddCookie(&http.Cookie{Name: "imglite_sess", Value: srv.signPayload(fmt.Sprintf("uid:%d:%d", u.ID, exp))})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	setPolicy := func(policy string, allowGuest, guestCaptcha bool) {
		cfg := model.DefaultSettings()
		cfg.URLFetchPolicy = policy
		cfg.AllowGuestUpload = allowGuest
		cfg.CaptchaOnGuestUpload = guestCaptcha
		cfg.SiteURL = "https://img.example.test"
		if err := saveFixtureSettings(t, store, cfg); err != nil {
			t.Fatal(err)
		}
	}

	body := fmt.Sprintf(`{"url":%q}`, ts.URL+"/pic.png")

	// Default "users": guest sees can_url_fetch=false and gets 403; user succeeds.
	setPolicy("users", true, false)
	boot := reqWithUser(http.MethodGet, "/api/app/bootstrap", "", nil)
	if !strings.Contains(boot.Body.String(), `"can_url_fetch":false`) {
		t.Fatalf("guest bootstrap should hide url fetch: %s", boot.Body.String())
	}
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("guest under users policy: got %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, usr); rec.Code != http.StatusOK {
		t.Fatalf("user under users policy: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	private, err := store.SaveStrategy(model.Strategy{Name: "restricted", Driver: "local", AdminOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{private.ID, private.ID + 1, -1} {
		selected := fmt.Sprintf(`{"url":%q,"strategy_id":%d}`, ts.URL+"/pic.png", id)
		rec := reqWithUser(http.MethodPost, "/api/app/upload-url", selected, usr)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "存储策略") {
			t.Errorf("unavailable strategy %d: got %d", id, rec.Code)
		}
	}

	// "admin_only": user gets 403, admin gets 200.
	setPolicy("admin_only", true, false)
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, usr); rec.Code != http.StatusForbidden {
		t.Fatalf("user under admin_only: got %d, want 403", rec.Code)
	}
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, adm); rec.Code != http.StatusOK {
		t.Fatalf("admin under admin_only: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// "off": even admin gets 403.
	setPolicy("off", true, false)
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, adm); rec.Code != http.StatusForbidden {
		t.Fatalf("admin under off: got %d, want 403", rec.Code)
	}

	// "all" with allow_guest_upload=false: guest gets 401.
	setPolicy("all", false, false)
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("guest with guest upload off: got %d, want 401", rec.Code)
	}

	// "all" with guest upload on and captcha on: guest missing captcha gets 400.
	setPolicy("all", true, true)
	if rec := reqWithUser(http.MethodPost, "/api/app/upload-url", body, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("guest without captcha: got %d, want 400 (%s)", rec.Code, rec.Body.String())
	}

	// "all" with guest upload on and captcha off: guest can fetch public image.
	setPolicy("all", true, false)
	boot = reqWithUser(http.MethodGet, "/api/app/bootstrap", "", nil)
	if !strings.Contains(boot.Body.String(), `"can_url_fetch":true`) {
		t.Fatalf("guest bootstrap under all policy should allow url fetch: %s", boot.Body.String())
	}
	rec := reqWithUser(http.MethodPost, "/api/app/upload-url", fmt.Sprintf(`{"url":%q,"visibility":"private"}`, ts.URL+"/pic.png"), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("guest private url fetch: got %d, want 400", rec.Code)
	}
	rec = reqWithUser(http.MethodPost, "/api/app/upload-url", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("guest under all policy: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var parsed struct {
		OK   bool        `json:"ok"`
		Data model.Image `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil || !parsed.OK || parsed.Data.Key == "" {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}
}
