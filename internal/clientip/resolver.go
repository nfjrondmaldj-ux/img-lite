// Package clientip resolves client addresses across explicitly trusted proxies.
package clientip

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"
)

type Config struct {
	Mode    string `json:"mode"`
	Trusted string `json:"trusted"`
	Header  string `json:"header"`
}

// Result.Trusted describes the direct peer, even when a missing or malformed
// address header forced IP to fall back to Peer.
type Result struct {
	Peer    string `json:"peer"`
	IP      string `json:"ip"`
	Source  string `json:"source"`
	Warning string `json:"warning"`
	Trusted bool   `json:"trusted"`
}

func addr(s string) netip.Addr {
	a, _ := netip.ParseAddr(s)
	return normalize(a)
}

func normalize(a netip.Addr) netip.Addr {
	// Unmap drops an IPv6 zone, so reject it before conversion.
	if !a.IsValid() || a.Zone() != "" {
		return netip.Addr{}
	}
	a = a.Unmap()
	if a.IsUnspecified() || a.IsMulticast() || (a.Is4() && a.As4() == [4]byte{255, 255, 255, 255}) {
		return netip.Addr{}
	}
	return a
}

// Resolve never echoes malformed input. An invalid peer leaves IP and Peer empty.
func (s *Resolver) Resolve(r *http.Request, cfg Config) Result {
	out := Result{Source: "RemoteAddr"}
	var peer netip.Addr
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		peer = normalize(ap.Addr())
	} else {
		peer = addr(r.RemoteAddr)
	}
	if !peer.IsValid() {
		out.Warning = "连接地址无效，已忽略转发头"
		return out
	}
	out.Peer = peer.String()
	out.IP = out.Peer
	p, err := compile(cfg)
	if err != nil {
		out.Warning = err.Error()
		return out
	}
	if p.header == "" {
		if peer.IsPrivate() || peer.IsLoopback() || r.Header.Values(forwardedFor) != nil || r.Header.Values(realIP) != nil || r.Header.Values(connectingIP) != nil {
			out.Warning = "疑似存在未配置的代理，直连模式仅使用连接地址"
		}
		return out
	}
	if cfg.Mode == "cloudflare" {
		p.proxies = s.current.Load().prefixes
	}
	if !p.trusts(peer) {
		out.Warning = "直接对端不在可信网段，已忽略转发头"
		return out
	}
	out.Trusted = true
	values := r.Header.Values(p.header)
	if len(values) == 0 {
		out.Warning = "可信代理未提供指定的客户端地址头"
		return out
	}
	visitor := p.visitor(values)
	if !visitor.IsValid() {
		out.Warning = "客户端地址头无效或代理链不完整，已回退至连接地址"
		return out
	}
	out.IP = visitor.String()
	out.Source = p.header
	return out
}

func (p policy) trusts(a netip.Addr) bool {
	for _, prefix := range p.proxies {
		if prefix.Contains(a) {
			return true
		}
	}
	return false
}

func (p policy) visitor(values []string) netip.Addr {
	if p.header != forwardedFor {
		// Single-value headers must have been overwritten by the trusted peer.
		if len(values) != 1 {
			return netip.Addr{}
		}
		return addr(strings.Trim(values[0], " 	"))
	}
	// Repeated XFF fields form one chain in wire order. Never skip a bad hop
	// or inspect the attacker-controlled part left of the first untrusted hop.
	for i := len(values) - 1; i >= 0; i-- {
		line := values[i]
		for {
			comma := strings.LastIndexByte(line, ',')
			a := addr(strings.Trim(line[comma+1:], " 	"))
			if !a.IsValid() || !p.trusts(a) {
				return a
			}
			if comma < 0 {
				break
			}
			line = line[:comma]
		}
	}
	return netip.Addr{}
}

const (
	realIP       = "X-Real-IP"
	forwardedFor = "X-Forwarded-For"
	connectingIP = "CF-Connecting-IP"
)

type policy struct {
	header  string
	proxies []netip.Prefix
}

// Validate checks a candidate without modifying the active resolver.
func Validate(cfg Config) error {
	_, err := compile(cfg)
	return err
}

func compile(cfg Config) (policy, error) {
	var p policy
	switch strings.ToLower(cfg.Header) {
	case "x-real-ip":
		p.header = realIP
	case "x-forwarded-for":
		p.header = forwardedFor
	case "cf-connecting-ip":
		p.header = connectingIP
	case "":
	default:
		return p, errors.New("不支持该客户端地址头")
	}
	switch cfg.Mode {
	case "", "direct":
		return policy{}, nil
	case "cloudflare":
		return policy{header: connectingIP}, nil
	case "proxy", "custom":
		if p.header == "" || (cfg.Mode == "proxy" && p.header == connectingIP) {
			return p, errors.New("请为当前反代模式指定允许的客户端地址头")
		}
	default:
		return p, errors.New("未知的客户端地址模式")
	}
	for _, s := range strings.FieldsFunc(cfg.Trusted, func(c rune) bool { return c == ',' || c == '\n' || c == '\r' }) {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if a := addr(s); a.IsValid() {
			p.proxies = append(p.proxies, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(s)
		if err != nil || prefix.Bits() == 0 || prefix != prefix.Masked() || prefix.Addr().Is4In6() || !normalize(prefix.Addr()).IsValid() {
			return p, errors.New("可信代理地址或网段无效，禁止全网信任")
		}
		p.proxies = append(p.proxies, prefix)
	}
	if len(p.proxies) == 0 {
		return p, errors.New("请指定可信代理地址或网段")
	}
	return p, nil
}
