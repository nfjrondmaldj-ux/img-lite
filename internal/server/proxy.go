package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"img-lite/internal/clientip"
	"img-lite/internal/model"
	"img-lite/internal/siteurl"
)

type networkKey struct{}
type requestNetwork struct {
	client    clientip.Result
	secure    bool
	base      string
	imageBase string
	mode      string
	revision  string
}

func (s *Server) proxies() *clientip.Resolver {
	s.proxyOnce.Do(func() {
		s.instanceID = rand.Text()
		s.resolver = clientip.New(s.store.DataDir())
	})
	return s.resolver
}

// Freeze the network policy and public origins for the whole request.
func (s *Server) withNetwork(r *http.Request, cfg model.SystemSettings) *http.Request {
	load := sync.OnceValue(func() requestNetwork { return s.resolveNetwork(r, cfg) })
	return r.WithContext(context.WithValue(r.Context(), networkKey{}, load))
}
func (s *Server) network(r *http.Request) requestNetwork {
	if load, ok := r.Context().Value(networkKey{}).(func() requestNetwork); ok {
		return load()
	}
	return s.resolveNetwork(r, s.store.GetSettings())
}
func (s *Server) resolveNetwork(r *http.Request, cfg model.SystemSettings) requestNetwork {
	resolver := s.proxies()
	info := resolver.Info()
	client := resolver.Resolve(r, cfg.Proxy)
	proto := r.Header.Values("X-Forwarded-Proto")
	secure := r.TLS != nil || (client.Trusted && len(proto) == 1 && strings.EqualFold(proto[0], "https"))
	base := siteurl.Base(cfg.SiteURL, r, secure)
	mode := cfg.Proxy.Mode
	if mode == "" {
		mode = "direct"
	}
	n := requestNetwork{client: client, secure: secure || strings.HasPrefix(base, "https://"), base: base, mode: mode, imageBase: activeImageOrigin(cfg)}
	if strings.HasPrefix(r.URL.Path, "/api/app/admin/proxy") {
		// Bind two diagnostic samples to one instance, effective policy and origin.
		if info != resolver.Info() {
			return n
		}
		policy, _ := json.Marshal([]any{s.instanceID, cfg.Proxy, cfg.SiteURL, base, info, r.Host, secure})
		n.revision = fmt.Sprintf("%x", sha256.Sum256([]byte(s.signPayload(string(policy)))))
	}
	return n
}
func (s *Server) baseURL(r *http.Request) string {
	if r == nil {
		base, _ := siteurl.Normalize(s.store.GetSettings().SiteURL)
		return base
	}
	return s.network(r).base
}

// Return a fingerprint, never the signed payload (which is reversible).
func (s *Server) networkRevision(cfg model.SystemSettings) string {
	raw, _ := json.Marshal([]any{cfg.Proxy, cfg.SiteURL, cfg.ImageBaseURL, cfg.ImageDomainMode})
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.signPayload("settings:"+string(raw)))))
}

func validateNetwork(cfg *model.SystemSettings) error {
	var err error
	if cfg.SiteURL, err = siteurl.Normalize(cfg.SiteURL); err != nil {
		return fmt.Errorf("主站地址无效：%w", err)
	}
	if cfg.ImageBaseURL, err = siteurl.Normalize(cfg.ImageBaseURL); err != nil {
		return fmt.Errorf("图片地址无效：%w", err)
	}
	return clientip.Validate(cfg.Proxy)
}

func (s *Server) proxyReport(r *http.Request) map[string]any {
	n := s.network(r)
	return map[string]any{"current": n.client, "cloudflare": s.proxies().Info(), "site_url": n.base, "mode": n.mode, "revision": n.revision, "checked_at": time.Now().Unix()}
}
func (s *Server) handleProxyInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.requireAdmin(w, r) == nil {
		return
	}
	report := s.proxyReport(r)
	report["proof"] = s.cutoverProof(s.network(r), time.Now().Unix())
	writeAppOK(w, report)
}
func (s *Server) proxyJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.requireAdmin(w, r) == nil {
		return false
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		writeAppErr(w, 415, "请使用 JSON 请求")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		writeAppErr(w, 400, "代理参数错误")
		return false
	}
	return true
}
func (s *Server) handleProxyPreview(w http.ResponseWriter, r *http.Request) {
	var cfg clientip.Config
	if !s.proxyJSON(w, r, &cfg) {
		return
	}
	if err := clientip.Validate(cfg); err != nil {
		writeAppErr(w, 400, err.Error())
		return
	}
	report := s.proxyReport(r)
	report["preview"] = s.proxies().Resolve(r, cfg)
	writeAppOK(w, report)
}
func (s *Server) handleProxyUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !s.proxyJSON(w, r, &req) {
		return
	}
	if !s.proxyUpdate.TryLock() {
		writeAppErr(w, 409, "网段正在更新")
		return
	}
	defer s.proxyUpdate.Unlock()
	if err := s.proxies().Update(r.Context()); err != nil {
		writeAppErr(w, 502, "Cloudflare 网段更新失败，已保留原有网段")
		return
	}
	writeAppOK(w, s.proxyReport(r))
}
