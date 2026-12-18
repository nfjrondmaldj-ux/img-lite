package clientip

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestCloudflare(t *testing.T) {
	s := New(t.TempDir())
	data, err := json.Marshal(s.Info())
	var info struct {
		Count   int     `json:"count"`
		Updated *string `json:"updated_at"`
	}
	if err != nil || json.Unmarshal(data, &info) != nil || info.Count != 22 || info.Updated == nil {
		t.Errorf("unexpected info: %s, %v", data, err)
	}
	cfg := Config{Mode: "cloudflare", Trusted: "10.0.0.1", Header: forwardedFor}
	for _, tc := range []struct {
		peer    string
		trusted bool
	}{
		{"::ffff:173.245.48.1", true}, {"104.27.255.255", true}, {"2606:4700::1", true}, {"2a06:98c7::1", true},
		{"10.0.0.1", false}, {"104.28.0.0", false}, {"2a06:98c8::", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set(forwardedFor, "198.51.100.12")
		noCF := s.Resolve(r, cfg)
		if noCF.Trusted != tc.trusted || noCF.IP != noCF.Peer || noCF.Warning == "" {
			t.Errorf("missing CF: %s: %+v", tc.peer, noCF)
		}
		r.Header.Set(connectingIP, "2001:db8::1")
		got := s.Resolve(r, cfg)
		if tc.trusted {
			if !got.Trusted || got.IP != "2001:db8::1" || got.Source != connectingIP || got.Warning != "" {
				t.Errorf("%s: %+v", tc.peer, got)
			}
		} else if got.Trusted || got.IP != got.Peer || got.Warning == "" {
			t.Errorf("untrusted %s: %+v", tc.peer, got)
		}
	}
}
