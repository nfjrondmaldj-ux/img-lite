package siteurl

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func TestBaseLocalSocket(t *testing.T) {
	for _, tt := range []struct {
		local, host string
		secure      bool
		want        string
	}{
		{"192.0.2.1:8080", "192.0.2.1:8080", false, "http://192.0.2.1:8080"},
		{"192.0.2.1:8080", "192.0.2.1:8080", true, "https://192.0.2.1:8080"},
		{"[2001:db8::1]:8080", "[2001:0DB8::1]:8080", true, "https://[2001:db8::1]:8080"},
		{"127.0.0.1:8080", "LOCALHOST:8080", false, "http://localhost:8080"},
		{"[::1]:8443", "localhost:8443", true, "https://localhost:8443"},
		{"[::1]:443", "[::1]", true, "https://[::1]"},
		{"127.0.0.1:80", "localhost", false, "http://localhost"},
		{"127.0.0.1:80", "localhost", true, ""},
		{"127.0.0.1:8080", "localhost", false, ""},
		{"127.0.0.1:8080", "127.0.0.2:8080", false, ""},
		{"127.0.0.1:8080", "localhost:8081", false, ""},
		{"127.0.0.1:8080", "localhost.example:8080", false, ""},
		{"127.0.0.1:8080", "127.0.0.1:08080", false, ""},
		{"127.0.0.1:8080", "127.0.0.1:8080/", false, ""},
		{"127.0.0.1:8080", "127.0.0.1:8080@evil.test", false, ""},
		{"127.0.0.1:8080", " 127.0.0.1:8080", false, ""},
		{"[::1]:443", "::1", true, ""},
		{"[::1]:443", "[::2]", true, ""},
		{"192.0.2.1:8080", "localhost:8080", false, ""},
		{"192.0.2.1:8080", "192.0.2.1:80", false, ""},
		{"192.0.2.1:8080", "evil.example:8080", false, ""},
		{"0.0.0.0:8080", "0.0.0.0:8080", false, ""},
		{"[::]:80", "[::]", false, ""},
		{"[fe80::1%eth0]:80", "[fe80::1]", false, ""},
	} {
		local := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(tt.local))
		r := &http.Request{Host: tt.host, Header: make(http.Header)}
		r = r.WithContext(context.WithValue(t.Context(), http.LocalAddrContextKey, local))
		r.Header.Set("X-Forwarded-Host", "192.0.2.1:8080")
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Forwarded", "host=evil.test;proto=http")
		for _, cfg := range []string{"", "https://bad.example/path"} {
			if got := Base(cfg, r, tt.secure); got != tt.want {
				t.Errorf("cfg=%q local=%q host=%q secure=%t: got %q, want %q", cfg, tt.local, tt.host, tt.secure, got, tt.want)
			}
		}
	}
}

func TestBaseConfigured(t *testing.T) {
	r := &http.Request{Host: "attacker.example", Header: make(http.Header)}
	r.Header.Set("X-Forwarded-Host", "attacker.example")
	if got := Base("HTTPS://Site.Example/", r, false); got != "https://site.example" {
		t.Errorf("configured site = %q", got)
	}
	if got := Base("http://IMG.example:8080/", nil, true); got != "http://img.example:8080" {
		t.Errorf("configured image origin = %q", got)
	}
	for _, cfg := range []string{"", "https://bad.example/path", "javascript:alert(1)"} {
		if Base(cfg, nil, true) != "" || Base(cfg, r, false) != "" {
			t.Errorf("expected relative links without a trusted base for %q", cfg)
		}
	}
}

func TestNormalizeRejectsInvalidOrigins(t *testing.T) {
	for _, raw := range []string{
		"/", "//host", "host", "ftp://host", "https:host", "https:///", "http://:80",
		"https://user:pw@host", "https://@host", "https://host/dir", "https://host//",
		"https://host/?", "https://host?x=1", "https://host#", "https://host/#part",
		`https://host\evil`, "https://host%2f", "https://%65xample.com", "https://host/%2e",
		"https://host\r\n", "http://host\t", "http://h ost", "http://foo,bar", "http://*",
		"http://.host", "http://a..b", "http://a_1", "http://-host", "http://host-", "http://K.net",
		"http://" + strings.Repeat("a", 64), "http://" + strings.Repeat("aaa.", 63) + "ab",
		"http://host:", "http://host:0", "http://host:080", "http://host:65536", "http://host:+1",
		"http://host:abc", "http://host:80:80", "http://::1", "http://[::1", "http://[::1]:",
		"http://[fe80::1%25eth0]", "http://[host]", "http://[127.0.0.1]:80", "http://[::g]",
		"http://256.1.2.3", "http://127.1", "http://0177.0.0.1", "http://0x7f000001", "http://2130706433",
	} {
		if got, err := Normalize(raw); err == nil || got != "" {
			t.Errorf("Normalize(%q) = %q, %v; want empty and error", raw, got, err)
		}
	}
}

func TestNormalizeOrigins(t *testing.T) {
	for _, tt := range []struct{ raw, want string }{
		{"", ""},
		{" HTTPS://CDN.Example.COM/ ", "https://cdn.example.com"},
		{"http://LOCALHOST:8080/", "http://localhost:8080"},
		{"https://img-1.example:443", "https://img-1.example:443"},
		{"http://intranet", "http://intranet"},
		{"http://192.0.2.18:1", "http://192.0.2.18:1"},
		{"https://[2001:0DB8::1]:65535/", "https://[2001:db8::1]:65535"},
		{"http://[::1]", "http://[::1]"},
	} {
		got, err := Normalize(tt.raw)
		if err != nil || got != tt.want {
			t.Errorf("Normalize(%q) = %q, %v; want %q, nil", tt.raw, got, err, tt.want)
		}
	}
}
