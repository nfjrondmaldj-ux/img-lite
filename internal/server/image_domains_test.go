package server

import (
	"encoding/json"
	"img-lite/internal/model"
	"img-lite/internal/tgbot"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageDomainLifecycle(t *testing.T) {
	s, u := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	h := s.Handler()
	const main = "https://site.example"
	const media = "https://media.example"
	cfg := s.store.GetSettings()
	cfg.SiteURL = main
	cfg.ImageBaseURL = media
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	cookies := httptest.NewRecorder()
	s.setSessionCookie(cookies, httptest.NewRequest("GET", main, nil), u.ID)
	call := func(method, host, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookies.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s%s: %d want %d", method, host, path, w.Code, want)
		}
		if host == "media.example" && len(w.Result().Cookies()) > 0 {
			t.Fatal("image host set cookie")
		}
		return w
	}
	save := func(body string, want int) {
		t.Helper()
		const p = "/api/app/admin/settings"
		var v struct {
			Data struct {
				Rev string `json:"network_revision"`
			}
		}
		if json.Unmarshal(call("GET", "site.example", p, "", 200).Body.Bytes(), &v) != nil || v.Data.Rev == "" {
			t.Fatal("settings unavailable")
		}
		call("PUT", "site.example", p, `{"network_revision":"`+v.Data.Rev+`",`+body+`}`, want)
	}
	no := false
	img, err := s.HandleBytesUpload(t.Context(), main, "telegram", u, "open.png", protectionPNG(t, 32, 32), UploadOverrides{ConvertWebP: &no, Visibility: "public"})
	if err != nil {
		t.Fatal(err)
	}
	orig := "/i/" + img.StoredPath
	th := "/t/" + img.Key + ".webp"
	links := func(base string) {
		t.Helper()
		s.PopulateImageLinksWithBase(main, img, nil)
		if img.Links.URL != base+orig || img.Links.ThumbnailURL != base+th || !strings.Contains(img.Links.Markdown, base+orig) || !strings.Contains(img.Links.BBCodeWithThumb, base+th) {
			t.Fatal("wrong generated origin", img.Links.URL)
		}
	}
	links(main)
	save(`"image_domain_mode":"active","image_domain_verified":true`, 400)
	save(`"image_domain_mode":"readonly","image_base_url":"https://site.example:9090"`, 400)
	save(`"image_domain_mode":"readonly","image_base_url":"http://media.example"`, 400)
	save(`"image_domain_mode":"readonly","site_url":"https://typo.example"`, 400)
	save(`"image_domain_mode":"readonly"`, 200)
	links(main)
	save(`"image_domain_mode":"active"`, 400)
	save(`"image_domain_mode":"active","image_domain_verified":true`, 200)
	links(media)
	frozen := s.withNetwork(httptest.NewRequest("GET", main+"/api/app/images", nil), s.store.GetSettings())
	s.PopulateImageLinks(frozen, img, nil)
	if img.Links.URL != media+orig {
		t.Fatal("public list did not use media")
	}
	for _, p := range []string{orig, th} {
		for _, host := range []string{"site.example", "media.example"} {
			call("GET", host, p, "", 200)
			call("HEAD", host, p, "", 200)
		}
	}
	for _, p := range []string{"/", "/setup", "/s/demo", "/api/app/admin/settings", "/api/app/bootstrap", "/i/../api/app/bootstrap", "/t/unknown.webp"} {
		call("GET", "media.example", p, "", 404)
	}
	call("POST", "media.example", "/api/app/login", "{}", 404)
	call("OPTIONS", "media.example", "/api/v1/upload", "", 404)
	call("GET", "other.example", orig, "", 421)
	s.PopulateImageLinksWithBase(main, img, map[int64]model.Strategy{img.StrategyID: {URLMode: "direct", CustomDomain: "https://direct.example"}})
	if !strings.HasPrefix(img.Links.URL, "https://direct.example/") || img.Links.ThumbnailURL != media+th {
		t.Fatal("direct precedence")
	}
	save(`"image_domain_mode":"off"`, 400)
	save(`"image_base_url":"https://else.example"`, 400)
	save(`"image_domain_mode":"readonly"`, 200)
	links(main)
	s.PopulateImageLinks(frozen, img, nil)
	if img.Links.URL != media+orig {
		t.Fatal("image origin changed halfway through list")
	}
	call("GET", "media.example", th, "", 200)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := url.Parse(main)
	cdn, _ := url.Parse(media)
	jar.SetCookies(home, cookies.Result().Cookies())
	if len(jar.Cookies(home)) != 1 || len(jar.Cookies(cdn)) != 0 {
		t.Fatal("wrong session cookie scope")
	}
	tags := map[string]string{}
	for _, p := range []string{orig, th} {
		for _, host := range []string{main, media} {
			resp := deliveryRequest(h, "GET", host+p, "", main)
			tag := resp.Header().Get("ETag")
			if tag == "" {
				t.Fatal("missing validator")
			}
			tags[host+p] = tag
			checkDelivery(t, deliveryRequest(h, "GET", host+p, tag, main), 304, "public, no-cache, must-revalidate", tag)
		}
	}
	vis := "private"
	if err := s.batchImages([]string{img.Key}, u, nil, &vis); err != nil {
		t.Fatal(err)
	}
	img.Visibility = vis
	links(main)
	for _, p := range []string{orig, th} {
		call("GET", "media.example", p, "", 404)
		call("GET", "site.example", p, "", 200)
		checkDelivery(t, deliveryRequest(h, "GET", main+p, tags[main+p], main), 403, "private, no-store", "")
		checkDelivery(t, deliveryRequest(h, "HEAD", media+p, tags[media+p], main), 404, "private, no-store", "")
	}
	if n, err := s.DeleteImagesAndFiles(t.Context(), []string{img.Key}, u); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for addr, tag := range tags {
		checkDelivery(t, deliveryRequest(h, "GET", addr, tag, main), 404, "private, no-store", "")
	}
	data, err := os.ReadFile(filepath.Join(s.store.DataDir(), "cache-purge.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for addr := range tags {
		if strings.Count(string(data), addr) != 2 {
			t.Errorf("missing private/delete records for %s", addr)
		}
	}
}
