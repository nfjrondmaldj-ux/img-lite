package clientip

import (
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Verified against https://www.cloudflare.com/ips-v4 and /ips-v6 on 2026-12-18.
const builtin4 = `173.245.48.0/20
103.21.244.0/22
103.22.200.0/22
103.31.4.0/22
141.101.64.0/18
108.162.192.0/18
190.93.240.0/20
188.114.96.0/20
197.234.240.0/22
198.41.128.0/17
162.158.0.0/15
104.16.0.0/13
104.24.0.0/14
172.64.0.0/13
131.0.72.0/22`

const builtin6 = `2400:cb00::/32
2606:4700::/32
2803:f800::/32
2405:b500::/32
2405:8100::/32
2a06:98c0::/29
2c0f:f248::/32`

type Resolver struct {
	file      string
	update    sync.Mutex
	transport http.RoundTripper
	current   atomic.Pointer[snapshot]
}

type snapshot struct {
	prefixes []netip.Prefix
	info     Info
}

// New loads a local snapshot without making any HTTP requests. An empty
// dataDir selects built-ins only and disables persistent updates.
func New(dataDir string) *Resolver {
	s := new(Resolver)
	table, err := (ranges{V4: builtin4, V6: builtin6}).parse()
	if err != nil {
		panic(err)
	} // invalid compiled-in table
	if dataDir != "" {
		s.file = filepath.Join(dataDir, "cloudflare-ips.json")
		if saved, err := load(s.file); err == nil {
			table = saved
		} else if !errors.Is(err, os.ErrNotExist) {
			table.info.Warning = "本地 Cloudflare 网段不可用，已使用内置网段"
		}
	}
	s.current.Store(table)
	return s
}

type Info struct {
	Count     int    `json:"count"`
	UpdatedAt string `json:"updated_at"`
	Warning   string `json:"warning,omitempty"`
}

func (s *Resolver) Info() Info { return s.current.Load().info }

type ranges struct {
	V4        string `json:"v4"`
	V6        string `json:"v6"`
	UpdatedAt string `json:"updated_at"`
}

func (r ranges) parse() (*snapshot, error) {
	table := new(snapshot)
	// Conservative floors for truncated feeds. A major aggregation or a
	// prefix wider than today's largest allocation requires manual review.
	if err := table.addFamily(r.V4, 32, 13, 10); err != nil {
		return nil, err
	}
	if err := table.addFamily(r.V6, 128, 29, 5); err != nil {
		return nil, err
	}
	table.info = Info{Count: len(table.prefixes), UpdatedAt: r.UpdatedAt}
	return table, nil
}

func (table *snapshot) addFamily(text string, width, minBits, minCount int) error {
	if len(text) > maxFeed {
		return errors.New("Cloudflare 网段数据过大")
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) < minCount || len(lines) > 128 {
		return errors.New("Cloudflare 网段数量异常")
	}
	for _, line := range lines {
		p, err := netip.ParsePrefix(strings.TrimSpace(line))
		a := p.Addr()
		if err != nil || a.BitLen() != width || p.Bits() < minBits || p != p.Masked() || !publicRange(p) {
			return errors.New("Cloudflare 网段格式、地址族或范围无效")
		}
		for _, other := range table.prefixes {
			if other.Overlaps(p) {
				return errors.New("Cloudflare 网段重复或重叠")
			}
		}
		table.prefixes = append(table.prefixes, p)
	}
	return nil
}

// IsGlobalUnicast also includes shared, reserved and documentation space.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("3fff::/20"),
}

func publicRange(p netip.Prefix) bool {
	a := p.Addr()
	if !a.IsGlobalUnicast() || a.IsPrivate() || (a.Is6() && a.As16()[0]>>5 != 1) { // IPv6 GUA: 2000::/3
		return false
	}
	for _, excluded := range nonPublic {
		if p.Overlaps(excluded) {
			return false
		}
	}
	return true
}
