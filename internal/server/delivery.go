package server

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lsky-lite/internal/model"
	"lsky-lite/internal/storage"
)

func matchDomainRule(host, rule string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	rule = strings.ToLower(strings.TrimSpace(rule))
	if host == "" || rule == "" {
		return false
	}
	if idx := strings.IndexByte(host, ':'); idx > 0 {
		host = host[:idx]
	}
	if strings.HasPrefix(rule, "*.") {
		suffix := rule[1:] // ".example.com"
		return strings.HasSuffix(host, suffix) || host == rule[2:]
	}
	return host == rule || strings.HasSuffix(host, "."+rule)
}

func (s *Server) checkRefererAllowed(r *http.Request) bool {
	cfg := s.store.GetSettings()
	if cfg.HotlinkMode == "" || cfg.HotlinkMode == "off" {
		return true
	}
	ref := strings.TrimSpace(r.Header.Get("Referer"))
	if ref == "" {
		return cfg.HotlinkAllowEmpty
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" {
		return cfg.HotlinkAllowEmpty
	}

	reqHost := strings.ToLower(r.Host)
	if idx := strings.IndexByte(reqHost, ':'); idx > 0 {
		reqHost = reqHost[:idx]
	}
	refHost := strings.ToLower(u.Host)
	if idx := strings.IndexByte(refHost, ':'); idx > 0 {
		refHost = refHost[:idx]
	}
	// Always allow our own dashboard / album share pages
	if refHost == reqHost {
		return true
	}

	rawLines := strings.FieldsFunc(cfg.HotlinkDomains, func(c rune) bool {
		return c == '\n' || c == '\r' || c == ',' || c == ';'
	})
	matched := false
	for _, rule := range rawLines {
		if matchDomainRule(refHost, rule) {
			matched = true
			break
		}
	}
	if cfg.HotlinkMode == "whitelist" {
		return matched
	}
	if cfg.HotlinkMode == "blacklist" {
		return !matched
	}
	return true
}

func (s *Server) canViewImage(r *http.Request, img *model.Image) bool {
	if img.Visibility != "private" {
		return true
	}
	if u := s.currentUser(r); u != nil {
		if u.Role == "admin" || u.ID == img.UserID {
			return true
		}
	}
	if img.AlbumID > 0 && s.hasAnyShareUnlockForAlbum(r, img.AlbumID) {
		return true
	}
	return false
}

func (s *Server) handleServeImage(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/i/")
	cleanRel, err := storage.CleanRelPath(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	img, err := s.store.GetImageByStoredPath(cleanRel)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if !s.canViewImage(r, img) {
		w.Header().Set("Cache-Control", "private, no-store")
		http.Error(w, "403 Forbidden (Private Image)", http.StatusForbidden)
		return
	}

	if !s.checkRefererAllowed(r) {
		w.Header().Set("Cache-Control", "private, no-store")
		http.Error(w, "403 Hotlink Protected", http.StatusForbidden)
		return
	}

	etag := `"` + img.MD5 + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	st, err := s.store.GetStrategy(img.StrategyID)
	if err != nil {
		http.Error(w, "Storage strategy missing", http.StatusNotFound)
		return
	}
	drv, err := storage.NewDriver(*st, s.store.DataDir())
	if err != nil {
		http.Error(w, "Storage driver error", http.StatusInternalServerError)
		return
	}
	rc, err := drv.Get(r.Context(), img.StoredPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", img.MimeType)
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if img.Visibility == "private" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		cfg := s.store.GetSettings()
		if cfg.HotlinkMode != "" && cfg.HotlinkMode != "off" {
			w.Header().Set("Vary", "Referer")
			w.Header().Set("Cache-Control", "public, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleServeThumbnail(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/t/")
	key := strings.TrimSuffix(name, ".webp")
	if key == "" || strings.ContainsAny(key, "/\\.") {
		http.NotFound(w, r)
		return
	}
	img, err := s.store.GetImageByKey(key)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !s.canViewImage(r, img) {
		w.Header().Set("Cache-Control", "private, no-store")
		http.Error(w, "403 Forbidden", http.StatusForbidden)
		return
	}
	if !s.checkRefererAllowed(r) {
		http.Error(w, "403 Hotlink Protected", http.StatusForbidden)
		return
	}

	thumbPath := filepath.Join(s.store.DataDir(), "thumbs", img.Key+".webp")
	f, err := os.Open(thumbPath)
	if err != nil {
		// Fallback to main image if local thumbnail file was cleared
		r.URL.Path = "/i/" + img.StoredPath
		s.handleServeImage(w, r)
		return
	}
	defer f.Close()

	etag := `"th-` + img.MD5 + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("ETag", etag)
	if img.Visibility == "private" {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	_, _ = io.Copy(w, f)
}
