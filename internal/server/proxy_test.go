package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"img-lite/internal/tgbot"
)

func TestDirectIdentityAndLinkOrigin(t *testing.T) {
	s, _ := protectionStore(t)
	s.loginFail = make(map[string][]int64)
	peer := "192.0.2.12"
	for range 8 {
		s.recordLoginFailure(peer)
	}
	for _, path := range []string{"/api/app/login", "/api/v1/tokens"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.RemoteAddr = peer + ":5680"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("CF-Connecting-IP", "192.0.2.33")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 429 {
			t.Errorf("%s ignored direct peer quota: %d", path, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "http://unknown.invalid/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := s.baseURL(r); got != "" {
		t.Errorf("unexpected external origin: %s", got)
	}
	if !isIPBlocked("2001:db8::9", "2001:0db8::9") {
		t.Error("equivalent IPv6 ban not applied")
	}
}

func TestProxyPreviewAndIsolation(t *testing.T) {
	s, u := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	handler := s.Handler()
	cookie := httptest.NewRecorder()
	s.setSessionCookie(cookie, httptest.NewRequest("GET", "/", nil), u.ID)
	const visitorA = "198.51.100.4"
	const visitorB = "198.51.100.5"
	call := func(method, path, body, ip string, admin bool, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if strings.HasSuffix(path, "/upload") {
			r = protectionMultipart(t, path, protectionPNG(t, 32, 32))
		} else {
			r.Header.Set("Content-Type", "application/json")
		}
		r.RemoteAddr = "192.0.2.2:5100"
		r.Header.Set("X-Real-IP", ip)
		r.Header.Set("X-Private-Test", "never-return-this")
		if admin {
			r.AddCookie(cookie.Result().Cookies()[0])
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s expected %d got %d", path, want, w.Code)
		}
		if strings.Contains(w.Body.String(), "never-return-this") {
			t.Fatal("diagnostic leaked header")
		}
		return w.Body.String()
	}
	const diag = "/api/app/admin/proxy"
	const settings = "/api/app/admin/settings"
	call("GET", diag, "", visitorA, false, 401)
	call("POST", diag+"/preview", "{}", visitorA, false, 401)
	call("POST", diag+"/cloudflare", "{}", visitorA, false, 401)
	var token struct {
		Data struct {
			Token string
			SXCU  map[string]any
		}
	}
	if json.Unmarshal([]byte(call("POST", "/api/app/tokens", `{}`, visitorA, true, 200)), &token) != nil || token.Data.Token == "" || token.Data.SXCU != nil {
		t.Error("expected a token without relative ShareX config")
	}
	const proposal = `{"mode":"proxy","trusted":"192.0.2.2/32","header":"X-Real-IP"}`
	var res struct {
		Data struct{ Current, Preview struct{ IP, Warning string } }
	}
	if err := json.Unmarshal([]byte(call("POST", diag+"/preview", proposal, visitorA, true, 200)), &res); err != nil {
		t.Fatal(err)
	}
	if res.Data.Current.IP != "192.0.2.2" || res.Data.Current.Warning == "" || res.Data.Preview.IP != visitorA {
		t.Fatalf("unexpected preview %+v", res.Data)
	}
	if got := call("GET", diag, "", visitorA, true, 200); strings.Contains(got, visitorA) {
		t.Fatal("preview changed live identity")
	}
	call("PUT", settings, `{"site_url":"https://bad.invalid/path"}`, visitorA, true, 400)
	call("PUT", settings, `{"image_base_url":"ftp://bad.invalid"}`, visitorA, true, 400)
	call("PUT", settings, `{"proxy":{"mode":"proxy","trusted":"bad"}}`, visitorA, true, 400)
	cfg := s.store.GetSettings()
	cfg.AllowGuestUpload = true
	cfg.CaptchaOnGuestUpload = false
	cfg.GuestPerMinLimit = 1
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	revision := func(response string) string {
		t.Helper()
		var v struct {
			Data struct {
				Revision string `json:"network_revision"`
			}
		}
		if json.Unmarshal([]byte(response), &v) != nil || v.Data.Revision == "" {
			t.Fatal("missing settings revision")
		}
		return v.Data.Revision
	}
	old := revision(call("GET", settings, "", visitorA, true, 200))
	fields["network_revision"] = old
	fields["proxy"] = json.RawMessage(proposal)
	fields["site_url"] = "https://app.example.org/"
	fields["image_base_url"] = "https://cdn.example.org"
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	fresh := revision(call("PUT", settings, string(raw), visitorA, true, 200))
	if fresh == old {
		t.Fatal("network revision unchanged")
	}
	call("PUT", settings, `{"proxy":{"mode":"direct","trusted":"","header":""}}`, visitorA, true, 409)
	call("PUT", settings, `{"site_url":"https://old.example.org","network_revision":"`+old+`"}`, visitorA, true, 409)
	call("PUT", settings, `{"site_name":"new"}`, visitorA, true, 200)
	if s.store.GetSettings().Proxy.Mode != "proxy" {
		t.Fatal("unrelated setting changed trust")
	}
	if !strings.Contains(call("POST", "/api/app/tokens", `{}`, visitorA, true, 200), `"RequestURL":"https://app.example.org/api/v1/upload"`) {
		t.Fatal("missing absolute ShareX URL")
	}
	const web = "/api/app/upload"
	const api = "/api/v1/upload"
	got := call("POST", web, "", visitorA, false, 200)
	if !strings.Contains(got, "https://app.example.org/i/") || strings.Contains(got, "cdn.example.org") {
		t.Fatal("unexpected link base")
	}
	if !strings.Contains(call("POST", api, "", visitorA, false, 400), "频率") {
		t.Fatal("quota not shared across routes")
	}
	call("POST", "/api/app/admin/block-ip", `{"ip":"198.51.100.4"}`, visitorA, true, 200)
	if !strings.Contains(call("POST", web, "", visitorA, false, 400), "限制上传") {
		t.Fatal("A was not blocked")
	}
	call("POST", api, "", visitorB, false, 200)
	for _, ip := range []string{visitorA, visitorB} {
		if n := s.store.GuestUploadCountSince(ip, 0); n != 1 {
			t.Fatalf("%s count %d", ip, n)
		}
	}
}
