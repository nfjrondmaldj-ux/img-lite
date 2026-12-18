package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"img-lite/internal/model"
	"img-lite/internal/siteurl"
)

type mediaRequestKey struct{}

func isMediaRequest(r *http.Request) bool { return r.Context().Value(mediaRequestKey{}) == true }
func originName(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
func domainOff(mode string) bool { return mode == "" || mode == "off" }
func validOrigins(c model.SystemSettings) bool {
	a, e := siteurl.Normalize(c.SiteURL)
	b, f := siteurl.Normalize(c.ImageBaseURL)
	return e == nil && f == nil && a != "" && b != "" && a == c.SiteURL && b == c.ImageBaseURL && originName(a) != originName(b) && (!strings.HasPrefix(a, "https://") || strings.HasPrefix(b, "https://"))
}
func checkDomainChange(old, next model.SystemSettings, verified bool) error {
	if !domainOff(old.ImageDomainMode) && (domainOff(next.ImageDomainMode) || old.SiteURL != next.SiteURL || old.ImageBaseURL != next.ImageBaseURL) {
		return errors.New("请保留已发布的图片域名和主站地址；停止生成新链接请选择只读模式")
	}
	if domainOff(next.ImageDomainMode) {
		return nil
	}
	if !validOrigins(next) {
		return errors.New("请配置主机名不同的主站与图片基址，HTTPS 主站须搭配 HTTPS 图片域名")
	}
	switch next.ImageDomainMode {
	case "readonly":
		return nil
	case "active":
		if old.ImageDomainMode == "active" || (old.ImageDomainMode == "readonly" && verified) {
			return nil
		}
		return errors.New("请先保存只读模式并验证图片域名")
	default:
		return errors.New("无效的图片域名模式")
	}
}
func activeImageOrigin(c model.SystemSettings) string {
	if c.ImageDomainMode == "active" && validOrigins(c) {
		return c.ImageBaseURL
	}
	return ""
}
func hostMatches(host, base string) bool {
	u, err := url.Parse(base)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, u.Host) {
		return true
	}
	port := ":80"
	if u.Scheme == "https" {
		port = ":443"
	}
	return strings.EqualFold(strings.TrimSuffix(host, port), strings.TrimSuffix(u.Host, port)) && (u.Port() == "" || ":"+u.Port() == port)
}

// Dispatch before SPA fallback, CORS and path redirects. Never authenticate an image host.
func (s *Server) routeImageHost(w http.ResponseWriter, r *http.Request, cfg model.SystemSettings) bool {
	if domainOff(cfg.ImageDomainMode) {
		return false
	}
	if !validOrigins(cfg) || (cfg.ImageDomainMode != "readonly" && cfg.ImageDomainMode != "active") {
		w.Header().Set("Cache-Control", "private, no-store")
		http.Error(w, "Invalid host configuration", 503)
		return true
	}
	if hostMatches(r.Host, cfg.SiteURL) {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if !hostMatches(r.Host, cfg.ImageBaseURL) {
		http.Error(w, "Misdirected Request", 421)
		return true
	}
	p := r.URL.Path
	if (r.Method != "GET" && r.Method != "HEAD") || p != path.Clean(p) || strings.Contains(p, `\`) {
		http.NotFound(w, r)
		return true
	}
	r = r.WithContext(context.WithValue(r.Context(), mediaRequestKey{}, true))
	switch {
	case strings.HasPrefix(p, "/i/"):
		s.handleServeImage(w, r)
	case strings.HasPrefix(p, "/t/"):
		s.handleServeThumbnail(w, r)
	default:
		http.NotFound(w, r)
	}
	return true
}
