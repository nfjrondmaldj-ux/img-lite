package clientip

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDirect(t *testing.T) {
	resolver := New("")
	for _, tc := range []struct {
		remote, want, spoof string
		warn                bool
	}{
		{"192.0.2.1:443", "192.0.2.1", "", false},
		{"[2001:0db8::1]:123", "2001:db8::1", "", false},
		{"::ffff:192.0.2.1", "192.0.2.1", "X-Forwarded-For", true},
		{"::1", "::1", "CF-Connecting-IP", true},
		{"bad:peer", "", "X-Real-IP", true},
		{"0.0.0.0:1", "", "", true},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.spoof != "" {
			r.Header.Set(tc.spoof, "secret")
		}
		got := resolver.Resolve(r, Config{})
		if got.Peer != tc.want || got.IP != tc.want || got.Source != "RemoteAddr" || got.Trusted || (got.Warning != "") != tc.warn || strings.Contains(got.Warning, "secret") {
			t.Errorf("%s: %+v", tc.remote, got)
		}
	}
}

func TestProxy(t *testing.T) {
	const trusted = "10.0.0.1, 2001:db8:abcd::/48\n10.0.0.2"
	const visitor = "198.51.100.9"
	for _, tc := range []struct {
		name, mode, header, peer string
		values                   []string
		want                     string
		trusted                  bool
	}{
		{"single", "proxy", realIP, "10.0.0.1", []string{" ::ffff:198.51.100.9 "}, visitor, true},
		{"untrusted private", "proxy", realIP, "10.0.0.3", []string{visitor}, "", false},
		{"missing", "proxy", realIP, "10.0.0.1", nil, "", true},
		{"duplicate", "proxy", realIP, "10.0.0.1", []string{visitor, visitor}, "", true},
		{"mapped zone", "proxy", realIP, "10.0.0.1", []string{"::ffff:198.51.100.9%bad"}, "", true},
		{"list", "proxy", realIP, "10.0.0.1", []string{visitor + ", 10.0.0.2"}, "", true},
		{"overwritten CF", "custom", connectingIP, "10.0.0.1", []string{"2001:db8::9"}, "2001:db8::9", true},
		{"invalid policy", "proxy", connectingIP, "10.0.0.1", []string{visitor}, "", false},
		{"xff stop before spoof", "proxy", forwardedFor, "2001:db8:abcd::3", []string{"secret, " + visitor + ", 10.0.0.2", "10.0.0.1"}, visitor, true},
		{"xff invalid hop", "proxy", forwardedFor, "10.0.0.1", []string{visitor + ", secret, 10.0.0.2"}, "", true},
		{"xff truncated", "proxy", forwardedFor, "10.0.0.1", []string{visitor + ", "}, "", true},
		{"xff only proxies", "custom", forwardedFor, "10.0.0.1", []string{"10.0.0.2"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.peer
			if tc.header != connectingIP {
				r.Header.Set(connectingIP, "192.0.2.33")
			}
			for _, v := range tc.values {
				r.Header.Add(tc.header, v)
			}
			res := New("")
			got := res.Resolve(r, Config{tc.mode, trusted, tc.header})
			if got.Peer != tc.peer || got.Trusted != tc.trusted || strings.Contains(got.Warning, "secret") {
				t.Fatalf("peer: %+v", got)
			}
			if tc.want == "" {
				if got.IP != tc.peer || got.Source != "RemoteAddr" || got.Warning == "" {
					t.Errorf("fallback: %+v", got)
				}
			} else if got.IP != tc.want || got.Source != tc.header || got.Warning != "" {
				t.Errorf("visitor: %+v", got)
			}
			if direct := res.Resolve(r, Config{Mode: "direct"}); direct.IP != tc.peer || direct.Trusted {
				t.Errorf("trial changed direct result: %+v", direct)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	for _, cfg := range []Config{
		{}, {Mode: "direct"}, {Mode: "cloudflare"},
		{"proxy", "127.0.0.1, 192.168.2.0/24\r\n::1\n2001:db8::/48\n", "x-real-ip"},
		{"proxy", "10.0.0.2", "X-Forwarded-For"},
		{"custom", "::1", "CF-Connecting-IP"},
	} {
		if err := Validate(cfg); err != nil {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
	for _, cfg := range []Config{
		{Mode: "auto"}, {Mode: "proxy", Header: "X-Real-IP"}, {"proxy", "::1", ""},
		{"proxy", "::1", "CF-Connecting-IP"}, {"custom", "::1", "Authorization"},
		{"custom", "10.0.0.1", "X-Real-IP\nX"}, {Mode: "direct", Header: "Host"},
	} {
		if Validate(cfg) == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
	for _, bad := range []string{" ,\n", "0.0.0.0/0", "::/0", "127.0.0.1/8", "::ffff:127.0.0.0/104", "fe80::1%eth0", "10.0.0.1,garbage"} {
		if Validate(Config{"custom", bad, "X-Real-IP"}) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
