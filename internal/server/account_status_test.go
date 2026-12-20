package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"img-lite/internal/model"
	"img-lite/internal/tgbot"
)

func TestDisabledAccountLosesWebAndBearerAccessWithoutRemovingPublicLinks(t *testing.T) {
	s, img, cookie := deliveryFixture(t)
	token, _, err := s.store.CreateAPIToken(img.UserID, "offline-fixture")
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string, authorize func(*http.Request), want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if authorize != nil {
			authorize(r)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d", path, w.Code, want)
		}
	}
	web := func(r *http.Request) { r.AddCookie(cookie) }
	api := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	call("/api/app/images", web, http.StatusOK)
	call("/api/v1/profile", api, http.StatusOK)
	if err := s.store.AdminUpdateUser(img.UserID, "user", "disabled", 1<<20, true, ""); err != nil {
		t.Fatal(err)
	}
	call("/api/app/images", web, http.StatusUnauthorized)
	call("/api/v1/profile", api, http.StatusUnauthorized)
	call("/i/sample.png", nil, http.StatusOK)
	call("/t/sample.webp", nil, http.StatusOK)
}

func TestDisabledUploadIsNotGuest(t *testing.T) {
	s, u := protectionStore(t)
	cfg, snapshot, err := s.store.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowGuestUpload = true
	cfg.CaptchaOnGuestUpload = false
	cfg.GuestPerMinLimit = 50
	if err := s.store.SaveSettings(t.Context(), snapshot, cfg); err != nil {
		t.Fatal(err)
	}
	token, _, err := s.store.CreateAPIToken(u.ID, "offline")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.setSessionCookie(rec, httptest.NewRequest("GET", "/", nil), u.ID)
	cookie := rec.Result().Cookies()[0]
	h := s.Handler()
	for _, status := range []string{"disabled", "active"} {
		if err := s.store.AdminUpdateUser(u.ID, "user", status, 1<<20, true, ""); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/api/app/upload", "/api/v1/upload"} {
			for _, identity := range []string{"guest", "cookie", "bearer"} {
				r := protectionMultipart(t, path, protectionPNG(t, 32, 32))
				switch identity {
				case "cookie":
					r.AddCookie(cookie)
				case "bearer":
					r.Header.Set("Authorization", "Bearer "+token)
				}
				want := http.StatusOK
				if status == "disabled" && identity != "guest" {
					want = http.StatusUnauthorized
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Errorf("%s %s %s got %d, want %d", path, status, identity, w.Code, want)
				}
			}
		}
	}
	for owner, want := range map[int64]int{0: 4, u.ID: 4} {
		var got int
		if err := s.store.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id=?`, owner).Scan(&got); err != nil || got != want {
			t.Errorf("owner %d got %d, want %d: %v", owner, got, want, err)
		}
	}
}

func TestUploadIdentityAndGuestPolicy(t *testing.T) {
	s, u := protectionStore(t)
	token, _, err := s.store.CreateAPIToken(u.ID, "offline")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.setSessionCookie(rec, httptest.NewRequest("GET", "/", nil), u.ID)
	cookie := "imglite_sess=" + rec.Result().Cookies()[0].Value
	bearer := "Bearer " + token
	h := s.Handler()
	data := protectionPNG(t, 32, 32)
	for _, captcha := range []bool{false, true} {
		cfg, snapshot, err := s.store.ReadSettingsForUpdate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cfg.AllowGuestUpload = true
		cfg.CaptchaProvider = "builtin"
		cfg.CaptchaOnGuestUpload = captcha
		cfg.GuestPerMinLimit = 50
		if err := s.store.SaveSettings(t.Context(), snapshot, cfg); err != nil {
			t.Fatal(err)
		}
		guest := http.StatusOK
		if captcha {
			guest = http.StatusBadRequest
		}
		for _, path := range []string{"/api/app/upload", "/api/v1/upload"} {
			for _, tc := range []struct {
				name          string
				auth, cookies []string
				want          int
			}{
				{"guest", nil, nil, guest},
				{"other cookie", nil, []string{"theme=dark"}, guest},
				{"session", nil, []string{cookie}, 200},
				{"bearer", []string{bearer}, nil, 200},
				{"empty", []string{""}, nil, 401},
				{"blank", []string{"  "}, []string{cookie}, 401},
				{"invalid token", []string{"Bearer invalid"}, []string{cookie}, 401},
				{"duplicate authorization", []string{bearer, bearer}, nil, 401},
				{"malformed session", nil, []string{`theme=dark; imglite_sess="`}, 401},
				{"duplicate session", nil, []string{cookie, cookie}, 401},
				{"duplicate inline", nil, []string{cookie + "; imglite_sess="}, 401},
			} {
				r := protectionMultipart(t, path, data)
				for _, v := range tc.auth {
					r.Header.Add("Authorization", v)
				}
				for _, v := range tc.cookies {
					r.Header.Add("Cookie", v)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != tc.want {
					t.Errorf("%s captcha=%v %s: got %d, want %d", path, captcha, tc.name, w.Code, tc.want)
				}
			}
		}
	}
}

func TestAppUploadKeepsExpectedOwner(t *testing.T) {
	s, first := protectionStore(t)
	second, err := s.store.CreateUser("second", "second@example.invalid", "unused", "user", 1<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.store.GetSettings()
	cfg.AllowGuestUpload = true
	cfg.CaptchaOnGuestUpload = false
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	mkCookie := func(id int64) *http.Cookie {
		w := httptest.NewRecorder()
		s.setSessionCookie(w, httptest.NewRequest("GET", "/", nil), id)
		return w.Result().Cookies()[0]
	}
	a, b := mkCookie(first.ID), mkCookie(second.ID)
	owner := strconv.FormatInt(first.ID, 10)
	h := s.Handler()
	for _, tc := range []struct {
		name     string
		cookie   *http.Cookie
		expected []string
		want     int
	}{
		{"matching account", a, []string{owner}, 200},
		{"matching guest", nil, []string{"guest"}, 200},
		{"logged out in another tab", nil, []string{owner}, 401},
		{"switched account", b, []string{owner}, 401},
		{"guest tab after login", a, []string{"guest"}, 401},
		{"ambiguous expected owner", a, []string{owner, owner}, 401},
		{"empty expected owner", a, []string{""}, 401},
		{"legacy browser or client", a, nil, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := protectionMultipart(t, "/api/app/upload", protectionPNG(t, 32, 32))
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			for _, v := range tc.expected {
				r.Header.Add("X-Upload-Owner", v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
	for id, want := range map[int64]int{0: 1, first.ID: 2, second.ID: 0} {
		var got int
		if err := s.store.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id=?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("owner %d: got %d rows, want %d: %v", id, got, want, err)
		}
	}
}

func TestUploadCommitRequiresActiveOwner(t *testing.T) {
	s, initial, _ := deliveryFixture(t)
	if err := s.store.AdminUpdateUser(initial.UserID, "user", "disabled", 1<<20, true, ""); err != nil {
		t.Fatal(err)
	}
	img := model.Image{Key: "pending", UserID: initial.UserID, AlbumID: initial.AlbumID, StrategyID: initial.StrategyID, SizeBytes: 100, OriginSizeBytes: 200}
	if err := s.commitUpload(t.Context(), &img, false); err == nil {
		t.Error("upload commit must require an active owner")
	}
	u, err := s.store.GetUserByID(img.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if u.UsedBytes != 0 || u.ImageCount != 1 {
		t.Fatalf("account counters changed: bytes=%d images=%d", u.UsedBytes, u.ImageCount)
	}
}

func TestBootstrapDistinguishesAnInvalidSessionFromAGuest(t *testing.T) {
	s, img, cookie := deliveryFixture(t)
	s.tgBot = tgbot.NewManager(s.store, nil, nil, nil, nil, nil)
	assertBootstrap := func(t *testing.T, c *http.Cookie, invalid, user bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/app/bootstrap", nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var res struct {
			Data struct {
				SessionInvalid *bool       `json:"session_invalid"`
				User           *model.User `json:"user"`
			} `json:"data"`
		}
		if err := json.NewDecoder(w.Body).Decode(&res); err != nil || w.Code != http.StatusOK {
			t.Fatalf("bootstrap: %d %v", w.Code, err)
		}
		if got := res.Data.SessionInvalid; got == nil || *got != invalid || (res.Data.User != nil) != user {
			t.Fatalf("want invalid=%t user present=%t; got invalid=%v user present=%t", invalid, user, got, res.Data.User != nil)
		}
	}
	t.Run("anonymous", func(t *testing.T) { assertBootstrap(t, nil, false, false) })
	t.Run("active", func(t *testing.T) { assertBootstrap(t, cookie, false, true) })
	t.Run("invalid", func(t *testing.T) {
		assertBootstrap(t, &http.Cookie{Name: cookie.Name, Value: "invalid-fixture"}, true, false)
	})
	if err := s.store.AdminUpdateUser(img.UserID, "user", "disabled", 1<<20, true, ""); err != nil {
		t.Fatal(err)
	}
	t.Run("disabled", func(t *testing.T) { assertBootstrap(t, cookie, true, false) })
}

func TestUploadVisibilityRequiresOwnerForPrivateImage(t *testing.T) {
	s, user := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.AllowGuestUpload = true
	cfg.CaptchaOnGuestUpload = false
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/app/upload", "/api/v1/upload"} {
		for _, tc := range []struct {
			visibility string
			member     bool
			status     int
		}{
			{"private", false, http.StatusBadRequest},
			{"public", false, http.StatusOK},
			{"private", true, http.StatusOK},
		} {
			r := protectionMultipart(t, path+"?visibility="+tc.visibility, protectionPNG(t, 32, 32))
			if tc.member {
				c := httptest.NewRecorder()
				s.setSessionCookie(c, r, user.ID)
				r.AddCookie(c.Result().Cookies()[0])
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Errorf("%s visibility=%s member=%t status=%d, want %d", path, tc.visibility, tc.member, w.Code, tc.status)
			}
		}
	}
	var orphaned int
	if err := s.store.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = 0 AND visibility = 'private'`).Scan(&orphaned); err != nil || orphaned != 0 {
		t.Fatalf("unexpected private rows without an owner: %d %v", orphaned, err)
	}
}
