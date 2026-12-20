package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCutoverSpecialAddresses(t *testing.T) {
	s, _ := protectionStore(t)
	for _, ip := range []string{"0.1.2.3", "127.0.0.1", "100.64.0.1", "192.0.2.4", "198.18.1.1", "198.51.100.1", "203.0.113.2", "240.0.0.1", "2001:db8::1", "2001:2::1", "3fff::1", "fec0::1", "64:ff9b::808:808", "::ffff:192.0.2.1"} {
		n := requestNetwork{revision: "test"}
		n.client.IP = ip
		if s.cutoverIP(n) != "" {
			t.Errorf("approved special address %s", ip)
		}
	}
	n := requestNetwork{revision: "test"}
	n.client.IP = "2606:4700:4700::1111"
	if s.cutoverIP(n) == "" {
		t.Error("rejected public IPv6")
	}
}

func TestCutoverRequiresTwoLiveExits(t *testing.T) {
	s, u := protectionStore(t)
	handler := s.Handler()
	cookie := httptest.NewRecorder()
	s.setSessionCookie(cookie, httptest.NewRequest("GET", "/", nil), u.ID)
	const a = "1.1.1.1"
	const b = "8.8.8.8"
	call := func(peer string, body map[string]any, want int) string {
		t.Helper()
		method, path := "GET", "/api/app/admin/proxy"
		if body != nil {
			method = "POST"
			path += "/verify"
		}
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Host = "app.example.org"
		r.RemoteAddr = peer + ":9012"
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie.Result().Cookies()[0])
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("expected %d, got %d", want, w.Code)
		}
		var v struct {
			Data struct {
				Proof  string
				Passed bool
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Data.Passed != (want == 200 && body != nil) {
			t.Fatal("wrong gate result")
		}
		return v.Data.Proof
	}
	proof := call(a, nil, 200)
	if proof == "" {
		t.Fatal("missing proof")
	}
	body := map[string]any{"proof": proof, "first": a, "second": b, "mode": "direct", "chain_confirmed": true, "backup_confirmed": true}
	call(a, body, 400)
	call(b, body, 200)
	// A cloned database and signing key must not make samples interchangeable.
	original := handler
	handler = (&Server{store: s.store}).Handler()
	call(b, body, 400)
	handler = original
	for key, v := range map[string]any{"proof": proof + "a", "first": b, "second": "8.8.4.4", "chain_confirmed": false, "backup_confirmed": false, "mode": "proxy"} {
		old := body[key]
		body[key] = v
		call(b, body, 400)
		body[key] = old
	}
	cfg := s.store.GetSettings()
	cfg.SiteURL = "https://app.example.org"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	call(b, body, 400)
	if call("127.0.0.1", nil, 200) != "" {
		t.Fatal("cannot approve a loopback peer")
	}
}
