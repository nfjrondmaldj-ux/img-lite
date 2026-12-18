package server

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Admission to a cutover check is stricter than normal request handling.
// Exclude special-use, example, transition and benchmarking networks.
var specialUse = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicExit(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip)) {
		return false
	}
	for _, prefix := range specialUse {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// A proof attests to an observed address, not to a browser identity. It is
// never accepted as authentication. Verification always samples exit B live.
func (s *Server) cutoverIP(n requestNetwork) string {
	ip, err := netip.ParseAddr(n.client.IP)
	if err != nil || n.client.Warning != "" || n.revision == "" || !publicExit(ip) || (n.client.Trusted && n.client.IP == n.client.Peer) {
		return ""
	}
	if n.mode == "cloudflare" && s.proxies().Info().Warning != "" {
		return ""
	}
	return ip.String()
}
func (s *Server) cutoverProof(n requestNetwork, now int64) string {
	ip := s.cutoverIP(n)
	if ip == "" {
		return ""
	}
	return s.signPayload(strings.Join([]string{"proxy-check", n.revision, ip, strconv.FormatInt(now, 10)}, "|"))
}
func (s *Server) handleProxyVerify(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Proof  string `json:"proof"`
		First  string `json:"first"`
		Second string `json:"second"`
		Mode   string `json:"mode"`
		Chain  bool   `json:"chain_confirmed"`
		Backup bool   `json:"backup_confirmed"`
	}
	if !s.proxyJSON(w, r, &q) {
		return
	}
	n := s.network(r)
	fail := func() {
		writeAppErr(w, 400, "未通过，不得切换：请确认备份、代理链及两个不同的公网出口，配置变更或超时后须重新采样")
	}
	payload, ok := s.verifyPayload(q.Proof)
	fields := strings.Split(payload, "|")
	if !ok || len(fields) != 4 || fields[0] != "proxy-check" || fields[1] != n.revision || !q.Chain || !q.Backup || q.Mode != n.mode {
		fail()
		return
	}
	first, e1 := netip.ParseAddr(q.First)
	second, e2 := netip.ParseAddr(q.Second)
	at, err := strconv.ParseInt(fields[3], 10, 64)
	now := time.Now().Unix()
	if err != nil || at > now || now-at > 600 || e1 != nil || e2 != nil || first == second || first.String() != fields[2] || second.String() != s.cutoverIP(n) {
		fail()
		return
	}
	writeAppOK(w, map[string]any{"passed": true, "first": fields[2], "second": n.client.IP, "mode": n.mode, "checked_at": now})
}
