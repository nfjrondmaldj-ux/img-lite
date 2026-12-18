package clientip

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Tests never open sockets, even when exercising the production URL selection.
func feeds(t *testing.T, v4, v6 string) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		t.Helper()
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 30*time.Second {
			t.Error("missing update timeout")
		}
		if r.Method != "GET" {
			t.Fatal(r.Method)
		}
		var data string
		switch r.URL.String() {
		case "https://www.cloudflare.com/ips-v4":
			data = v4
		case "https://www.cloudflare.com/ips-v6":
			data = v6
		default:
			t.Fatalf("unexpected URL %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	}
}

func TestRejectedUpdateKeepsSnapshot(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	s.transport = feeds(t, builtin4, builtin6)
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	old := s.Info()
	before, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(t *testing.T, transport roundTrip) {
		t.Helper()
		s.transport = transport
		if err := s.Update(context.Background()); err == nil {
			t.Fatal("accepted unsafe update")
		}
		after, err := os.ReadFile(s.file)
		if err != nil || !bytes.Equal(before, after) || s.Info() != old || New(dir).Info() != old {
			t.Fatalf("lost last known good table (%v)", err)
		}
	}
	for _, tc := range []struct{ name, v4, v6 string }{
		{"empty", builtin4, ""}, {"partial", "173.245.48.0/20", builtin6},
		{"swapped", builtin6, builtin4}, {"bad", builtin4, builtin6 + "\nbad"},
		{"duplicate", builtin4, builtin6 + "\n2606:4700::/32"},
		{"overlap", builtin4 + "\n104.16.0.0/16", builtin6},
		{"private", builtin4 + "\n10.0.0.0/24", builtin6},
		{"carrier NAT", builtin4 + "\n100.64.0.0/24", builtin6},
		{"reserved", builtin4 + "\n240.0.0.0/24", builtin6},
		{"reserved6", builtin4, builtin6 + "\n::1:0:0/96"},
		{"host bits", builtin4, builtin6 + "\n2400:aaaa::1/32"},
		{"wide4", builtin4 + "\n8.0.0.0/8", builtin6},
		{"wide6", builtin4, builtin6 + "\n3000::/16"},
		{"mapped", builtin4, builtin6 + "\n::ffff:192.0.2.0/120"},
		{"oversize", builtin4, builtin6 + strings.Repeat("\n", 65536)},
	} {
		t.Run(tc.name, func(t *testing.T) { reject(t, feeds(t, tc.v4, tc.v6)) })
	}
	for _, status := range []int{302, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			reject(t, func(r *http.Request) (*http.Response, error) {
				resp, err := feeds(t, builtin4, builtin6)(r)
				if r.URL.Path == "/ips-v6" {
					resp.StatusCode = status
					resp.Header = http.Header{"Location": {"https://example.invalid/"}}
				}
				return resp, err
			})
		})
	}
}

func TestInvalidCache(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	for _, bad := range []ranges{{V4: builtin4, V6: builtin6, UpdatedAt: "bad"}, {V4: builtin4 + "\n0.0.0.0/0", V6: builtin6, UpdatedAt: "2026-01-02T00:00:00Z"}} {
		data, err := json.Marshal(bad)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.file, data, 0600); err != nil {
			t.Fatal(err)
		}
		got := New(dir).Info()
		if got.Warning == "" || got.Count != 22 || got.UpdatedAt != "" {
			t.Errorf("invalid cache: %+v", got)
		}
	}
}

func TestCancelAndSaveFailure(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	before := s.Info()
	s.transport = feeds(t, builtin4, builtin6)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Update(ctx); !errors.Is(err, context.Canceled) || s.Info() != before {
		t.Fatalf("canceled: %v, %+v", err, s.Info())
	}
	if err := os.Mkdir(s.file, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background()); err == nil || s.Info() != before {
		t.Fatalf("rename failed: %v, %+v", err, s.Info())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("file leak: %v %v", entries, err)
	}
}

func TestResolveWhileUpdating(t *testing.T) {
	s := New(t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	s.transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		body := strings.Replace(builtin4, "173.245.48.0/20", "173.245.48.0/21", 1)
		if r.URL.Path == "/ips-v6" {
			close(started)
			<-release
			body = builtin6
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	done := make(chan error, 1)
	go func() { done <- s.Update(context.Background()) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("unexpected early return: %v", err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "173.245.63.1"
	r.Header.Set(connectingIP, "192.0.2.1")
	cfg := Config{Mode: "cloudflare"}
	if !s.Resolve(r, cfg).Trusted || s.Info().UpdatedAt != "" {
		t.Error("published partial table")
	}
	if err := s.Update(context.Background()); err == nil {
		t.Error("accepted concurrent update")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.Resolve(r, cfg).Trusted || s.Info().UpdatedAt == "" {
		t.Error("new table not published")
	}
}

func TestUpdate(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	v4 := strings.Replace(builtin4, "173.245.48.0/20", "173.245.48.0/21", 1)
	v6 := strings.Replace(builtin6, "2606:4700::/32", "2606:4700::/33", 1)
	s.transport = feeds(t, v4, v6)
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	info := s.Info()
	if _, err := time.Parse(time.RFC3339, info.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("snapshot: %v %v", files, err)
	}
	fi, err := os.Stat(filepath.Join(dir, files[0].Name()))
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("file permissions: %v, %v", fi, err)
	}
	for _, resolver := range []*Resolver{s, New(dir)} {
		if resolver.Info() != info {
			t.Fatalf("info changed: %+v", resolver.Info())
		}
		for peer, want := range map[string]bool{"173.245.48.1": true, "173.245.63.1": false, "2606:4700::1": true, "2606:4700:ffff::1": false} {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = peer
			r.Header.Set(connectingIP, "192.0.2.1")
			if got := resolver.Resolve(r, Config{Mode: "cloudflare"}); got.Trusted != want {
				t.Errorf("%s: %+v", peer, got)
			}
		}
	}
}
