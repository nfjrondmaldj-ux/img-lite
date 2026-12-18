// Package siteurl validates public origins and resolves safe link bases.
package siteurl

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

var errOrigin = errors.New("expected an HTTP(S) origin without credentials, path, query or fragment")

// Base returns the configured site or image origin, or an empty prefix for
// relative links if the request cannot be tied to the local TCP endpoint.
// The caller supplies the trusted scheme decision; no forwarding headers are read.
func Base(configured string, r *http.Request, secure bool) string {
	if base, err := Normalize(configured); err == nil && base != "" {
		return base
	}
	if r == nil {
		return ""
	}
	local, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if local == nil || local.Zone != "" || local.Port < 1 || local.Port > 65535 {
		return ""
	}
	ip := local.AddrPort().Addr().Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() {
		return ""
	}
	host, port, ok := splitAuthority(r.Host)
	if !ok || (host != ip.String() && !(host == "localhost" && ip.IsLoopback())) {
		return ""
	}
	scheme, defaultPort := "http", "80"
	if secure {
		scheme, defaultPort = "https", "443"
	}
	effectivePort := port
	if effectivePort == "" {
		effectivePort = defaultPort
	}
	if effectivePort != strconv.Itoa(local.Port) {
		return ""
	}
	return scheme + "://" + joinAuthority(host, port)
}

// Normalize accepts an empty setting or an HTTP(S) origin with an optional root slash.
func Normalize(raw string) (string, error) {
	raw = strings.Trim(raw, " ")
	if raw == "" {
		return "", nil
	}
	scheme, authority, ok := strings.Cut(raw, "://")
	scheme = strings.ToLower(scheme)
	if !ok || (scheme != "http" && scheme != "https") {
		return "", errOrigin
	}
	host, port, ok := splitAuthority(strings.TrimSuffix(authority, "/"))
	if !ok {
		return "", errOrigin
	}
	return scheme + "://" + joinAuthority(host, port), nil
}

func joinAuthority(host, port string) string {
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func splitAuthority(s string) (host, port string, ok bool) {
	if len(s) > 259 || strings.Contains(s, "%") { // 253-byte DNS name plus :65535; no escapes or zones
		return "", "", false
	}
	host = s
	bracketed := strings.HasPrefix(s, "[")
	if bracketed && strings.HasSuffix(s, "]") {
		host = s[1 : len(s)-1]
	} else if strings.Contains(s, ":") {
		var err error
		host, port, err = net.SplitHostPort(s)
		if err != nil || port == "" || port[0] == '0' {
			return "", "", false
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", "", false
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String(), port, addr.Is6() == bracketed
	}
	if bracketed || len(host) > 253 || !dnsName.MatchString(host) || numericEnd.MatchString(host) {
		return "", "", false
	}
	return strings.ToLower(host), port, true
}

const label = `[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?`

var (
	dnsName = regexp.MustCompile(`^` + label + `(?:\.` + label + `)*$`)
	// Browsers can reinterpret nonstandard numeric names as IPv4 addresses.
	// Only accept IP literals already parsed by netip above.
	numericEnd = regexp.MustCompile(`(?:^|\.)(?:[0-9]+|0[xX][0-9a-fA-F]*)$`)
)
