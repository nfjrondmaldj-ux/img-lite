package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
	"img-lite/internal/siteurl"
	"img-lite/internal/tgbot"
)

const (
	remoteFetchUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	remoteFetchDialTime  = 5 * time.Second
	remoteFetchTotalTime = 20 * time.Second
	remoteFetchMaxHops   = 3
	remoteFetchMaxHTML   = 512 << 10
	remoteFetchMaxURLLen = 2048
)

var (
	errURLInvalid     = errors.New("链接格式无效，仅支持 http:// 或 https:// 公网地址")
	errURLBlocked     = errors.New("目标地址不允许访问（已拦截内网或本机域名）")
	errURLNotImage    = errors.New("目标链接不是受支持的图片格式（JPG / PNG / WebP / GIF）")
	errURLNoOGImage   = errors.New("该网页未找到可提取的封面图（og:image / twitter:image）")
	errURLFetchFailed = errors.New("无法拉取远端资源，可能超时、被防盗链拦截或目标站异常")
	errURLForbidden   = errors.New("当前站点未对您开放网络链接转存功能")
)

type fetchedRemoteFile struct {
	file     *os.File
	size     int64
	filename string
}

func (f *fetchedRemoteFile) Close() {
	if f == nil || f.file == nil {
		return
	}
	name := f.file.Name()
	_ = f.file.Close()
	if name != "" {
		_ = os.Remove(name)
	}
	f.file = nil
}

func validURLFetchPolicy(p string) bool {
	switch p {
	case "off", "admin_only", "users", "all":
		return true
	default:
		return false
	}
}

func isPublicRemoteIP(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	return publicExit(a.Unmap())
}

func normalizedHostname(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			raw = u.Hostname()
		}
	} else if h, _, err := net.SplitHostPort(raw); err == nil {
		raw = h
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
}

func (s *Server) blockedFetchHosts(cfg model.SystemSettings, reqHost string) map[string]struct{} {
	out := make(map[string]struct{}, 3)
	for _, candidate := range []string{cfg.SiteURL, cfg.ImageBaseURL, reqHost} {
		if h := normalizedHostname(candidate); h != "" {
			out[h] = struct{}{}
		}
	}
	return out
}

func (s *Server) isRemoteIPAllowed(a netip.Addr) bool {
	if s != nil && s.remoteIPAllowed != nil {
		return s.remoteIPAllowed(a)
	}
	return isPublicRemoteIP(a)
}

func (s *Server) lookupRemoteIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if s != nil && s.remoteLookup != nil {
		return s.remoteLookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (s *Server) validateRemoteURL(rawURL string, blockedHosts map[string]struct{}) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || len(rawURL) > remoteFetchMaxURLLen {
		return nil, errURLInvalid
	}
	for _, ch := range rawURL {
		if ch < 0x20 || ch == 0x7f {
			return nil, errURLInvalid
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errURLInvalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errURLInvalid
	}
	if u.User != nil {
		return nil, errURLInvalid
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return nil, errURLInvalid
	}
	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return nil, errURLInvalid
		}
	}
	if _, blocked := blockedHosts[host]; blocked {
		return nil, errURLBlocked
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		if addr, err := netip.ParseAddr(host); err != nil || !s.isRemoteIPAllowed(addr) {
			return nil, errURLBlocked
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !s.isRemoteIPAllowed(addr) {
			return nil, errURLBlocked
		}
	}
	return u, nil
}

func (s *Server) remoteHTTPClient(blockedHosts map[string]struct{}) *http.Client {
	dialer := &net.Dialer{
		Timeout:   remoteFetchDialTime,
		KeepAlive: 15 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 nil, // Never route through environment proxies that bypass SSRF checks.
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableKeepAlives:     true,
		MaxIdleConns:          1,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errURLInvalid
			}
			cleanHost := strings.ToLower(strings.TrimSuffix(host, "."))
			if _, blocked := blockedHosts[cleanHost]; blocked {
				return nil, errURLBlocked
			}
			var addrs []netip.Addr
			if ip, err := netip.ParseAddr(cleanHost); err == nil {
				addrs = []netip.Addr{ip}
			} else {
				addrs, err = s.lookupRemoteIPs(ctx, cleanHost)
				if err != nil || len(addrs) == 0 {
					return nil, errURLFetchFailed
				}
			}
			validated := make([]netip.Addr, 0, len(addrs))
			for _, ip := range addrs {
				if !s.isRemoteIPAllowed(ip) {
					return nil, errURLBlocked
				}
				validated = append(validated, ip.Unmap())
			}
			var lastErr error
			for _, ip := range validated {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, errURLFetchFailed
			}
			return nil, errURLFetchFailed
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   remoteFetchTotalTime,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// net/http may synthesize a full URL including the previous query.
			req.Header.Del("Referer")
			if len(via) >= remoteFetchMaxHops {
				return errURLFetchFailed
			}
			if _, err := s.validateRemoteURL(req.URL.String(), blockedHosts); err != nil {
				return err
			}
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			if len(via) > 0 {
				prev := via[len(via)-1]
				// Only the cover request sets an explicit origin. Never restore it after a downgrade.
				ref := prev.Referer()
				if ref != "" && ref == via[0].Referer() && !(prev.URL.Scheme == "https" && req.URL.Scheme == "http") {
					if origin, err := url.Parse(ref); err == nil && origin.Host != "" && ref == origin.Scheme+"://"+origin.Host+"/" &&
						(origin.Scheme == "http" || (origin.Scheme == "https" && req.URL.Scheme == "https")) {
						req.Header.Set("Referer", ref)
					}
				}
			}
			return nil
		},
	}
}

func isSupportedImagePrefix(head []byte) bool {
	if len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff {
		return true // JPEG
	}
	if len(head) >= 8 && bytes.Equal(head[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return true // PNG
	}
	if len(head) >= 6 && (bytes.Equal(head[:6], []byte("GIF87a")) || bytes.Equal(head[:6], []byte("GIF89a"))) {
		return true // GIF
	}
	if len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")) {
		return true // WebP
	}
	return false
}

func looksLikeHTML(contentType string, head []byte) bool {
	if mt, _, err := mime.ParseMediaType(contentType); err == nil {
		mt = strings.ToLower(mt)
		if mt == "text/html" || mt == "application/xhtml+xml" {
			return true
		}
	}
	trimmed := bytes.TrimSpace(head)
	if len(trimmed) > 64 {
		trimmed = trimmed[:64]
	}
	lower := strings.ToLower(string(trimmed))
	return strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") || strings.HasPrefix(lower, "<head")
}

func filenameFromRemoteURL(u *url.URL, h http.Header) string {
	if cd := h.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if name := strings.TrimSpace(params["filename"]); name != "" {
				name = path.Base(strings.ReplaceAll(name, "\\", "/"))
				if name != "" && name != "." && name != "/" {
					return name
				}
			}
		}
	}
	if u != nil && u.Path != "" {
		if base := path.Base(u.Path); base != "" && base != "." && base != "/" {
			if unesc, err := url.PathUnescape(base); err == nil && strings.TrimSpace(unesc) != "" {
				base = unesc
			}
			base = path.Base(strings.ReplaceAll(base, "\\", "/"))
			if base != "" && base != "." && base != "/" {
				return base
			}
		}
	}
	return "remote-image"
}

func saveLimitedTemp(head []byte, rest io.Reader, maxBytes int64) (*os.File, int64, error) {
	f, err := os.CreateTemp("", "imglite-url-*")
	if err != nil {
		return nil, 0, errImageBusy
	}
	cleanup := func() {
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	if int64(len(head)) > maxBytes {
		cleanup()
		return nil, 0, fmt.Errorf("%w：远端图片不得超过 %d MiB", imaging.ErrImageLimit, maxBytes>>20)
	}
	var total int64
	if len(head) > 0 {
		n, err := f.Write(head)
		if err != nil {
			cleanup()
			return nil, 0, errImageBusy
		}
		total += int64(n)
	}
	remain := maxBytes - total
	n, err := io.Copy(f, io.LimitReader(rest, remain+1))
	if err != nil {
		cleanup()
		return nil, 0, errURLFetchFailed
	}
	total += n
	if total > maxBytes {
		cleanup()
		return nil, 0, fmt.Errorf("%w：远端图片不得超过 %d MiB", imaging.ErrImageLimit, maxBytes>>20)
	}
	if total == 0 {
		cleanup()
		return nil, 0, errURLNotImage
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, 0, errImageBusy
	}
	return f, total, nil
}

func (s *Server) fetchRemoteImage(ctx context.Context, rawURL string, maxBytes int64, blockedHosts map[string]struct{}) (*fetchedRemoteFile, error) {
	u, err := s.validateRemoteURL(rawURL, blockedHosts)
	if err != nil {
		return nil, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, remoteFetchTotalTime)
	defer cancel()

	client := s.remoteHTTPClient(blockedHosts)
	return s.fetchRemoteOnce(fetchCtx, client, u, "", maxBytes, blockedHosts, true)
}

func (s *Server) fetchRemoteOnce(ctx context.Context, client *http.Client, target *url.URL, referer string, maxBytes int64, blockedHosts map[string]struct{}, allowHTML bool) (*fetchedRemoteFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errURLInvalid
	}
	req.Header.Set("User-Agent", remoteFetchUserAgent)
	if allowHTML {
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,text/html;q=0.9,*/*;q=0.8")
	} else {
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, mapRemoteFetchErr(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errURLFetchFailed
	}

	// A short clean body is fine; a transport-level unexpected EOF is not.
	head, readErr := io.ReadAll(io.LimitReader(resp.Body, min(4096, maxBytes+1)))
	if readErr != nil {
		return nil, mapRemoteFetchErr(readErr)
	}

	if isSupportedImagePrefix(head) {
		tmp, size, err := saveLimitedTemp(head, resp.Body, maxBytes)
		if err != nil {
			return nil, err
		}
		return &fetchedRemoteFile{
			file:     tmp,
			size:     size,
			filename: filenameFromRemoteURL(resp.Request.URL, resp.Header),
		}, nil
	}

	if allowHTML && looksLikeHTML(resp.Header.Get("Content-Type"), head) {
		var htmlBuf bytes.Buffer
		htmlBuf.Write(head)
		if restLimit := int64(remoteFetchMaxHTML - len(head)); restLimit > 0 {
			if _, err := io.Copy(&htmlBuf, io.LimitReader(resp.Body, restLimit)); err != nil {
				return nil, mapRemoteFetchErr(err)
			}
		}
		_ = resp.Body.Close()

		pageURL := resp.Request.URL
		coverRaw := extractHTMLCoverImage(htmlBuf.Bytes(), pageURL)
		if coverRaw == "" {
			return nil, errURLNoOGImage
		}
		coverURL, err := s.validateRemoteURL(coverRaw, blockedHosts)
		if err != nil {
			return nil, err
		}
		pageRef := ""
		if pageURL != nil && pageURL.Host != "" && (strings.EqualFold(pageURL.Scheme, "http") || strings.EqualFold(coverURL.Scheme, "https")) {
			pageRef = pageURL.Scheme + "://" + pageURL.Host + "/"
		}
		return s.fetchRemoteOnce(ctx, client, coverURL, pageRef, maxBytes, blockedHosts, false)
	}

	return nil, errURLNotImage
}

func mapRemoteFetchErr(err error) error {
	switch {
	case errors.Is(err, errURLInvalid):
		return errURLInvalid
	case errors.Is(err, errURLBlocked):
		return errURLBlocked
	case errors.Is(err, errURLNotImage):
		return errURLNotImage
	case errors.Is(err, errURLNoOGImage):
		return errURLNoOGImage
	case errors.Is(err, imaging.ErrImageLimit):
		return err
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return errURLFetchFailed
	}
}

// extractHTMLCoverImage scans <meta> tags in an HTML document without external
// dependencies and returns the highest-priority resolved cover image URL.
func extractHTMLCoverImage(doc []byte, base *url.URL) string {
	priorities := map[string]int{
		"og:image:secure_url": 1,
		"og:image":            2,
		"twitter:image":       3,
		"twitter:image:src":   4,
	}
	bestRank := 999
	bestURL := ""

	s := string(doc)
	pos := 0
	for pos < len(s) {
		idx := strings.IndexByte(s[pos:], '<')
		if idx < 0 {
			break
		}
		start := pos + idx
		// Match on the original bytes: Unicode case folding can change byte offsets.
		if len(s)-start < 5 || !strings.EqualFold(s[start:start+5], "<meta") {
			pos = start + 1
			continue
		}
		// Ensure tag boundary (<meta followed by whitespace or > or /).
		after := start + 5
		if after < len(s) && s[after] != ' ' && s[after] != '\t' && s[after] != '\n' && s[after] != '\r' && s[after] != '/' && s[after] != '>' {
			pos = after
			continue
		}
		end := findTagEnd(s, after)
		if end < 0 {
			break
		}
		attrs := parseHTMLAttrs(s[after:end])
		key := strings.ToLower(strings.TrimSpace(attrs["property"]))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(attrs["name"]))
		}
		if rank, ok := priorities[key]; ok && rank < bestRank {
			content := strings.TrimSpace(html.UnescapeString(attrs["content"]))
			if resolved := resolveCoverURL(content, base); resolved != "" {
				bestRank = rank
				bestURL = resolved
				if bestRank == 1 {
					break
				}
			}
		}
		pos = end + 1
	}
	return bestURL
}

func findTagEnd(s string, from int) int {
	var quote byte
	for i := from; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func parseHTMLAttrs(raw string) map[string]string {
	attrs := make(map[string]string, 4)
	i := 0
	n := len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r' || raw[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		kStart := i
		for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' && raw[i] != '/' {
			i++
		}
		key := strings.ToLower(raw[kStart:i])
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n || raw[i] != '=' {
			if key != "" {
				attrs[key] = ""
			}
			continue
		}
		i++ // skip '='
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		var val string
		if raw[i] == '"' || raw[i] == '\'' {
			q := raw[i]
			i++
			vStart := i
			for i < n && raw[i] != q {
				i++
			}
			val = raw[vStart:i]
			if i < n {
				i++
			}
		} else {
			vStart := i
			for i < n && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' {
				i++
			}
			val = raw[vStart:i]
		}
		if key != "" {
			attrs[key] = val
		}
	}
	return attrs
}

func resolveCoverURL(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return u.String()
}

// POST /api/app/upload-url
func (s *Server) handleAppUploadURL(w http.ResponseWriter, r *http.Request) {
	u, anonymous := s.uploadIdentity(r)
	cfg, readErr := s.store.ReadSettings()
	if readErr != nil {
		writeAppErr(w, http.StatusServiceUnavailable, errImageBusy.Error())
		return
	}
	if u == nil && !anonymous {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	if values := r.Header.Values("X-Upload-Owner"); len(values) != 0 {
		owner := "guest"
		if u != nil {
			owner = strconv.FormatInt(u.ID, 10)
		}
		if len(values) != 1 || values[0] != owner {
			writeAppErr(w, http.StatusUnauthorized, "登录状态已变化，请刷新后重试")
			return
		}
	}
	if !cfg.AllowsURLFetch(u) {
		if u == nil && !cfg.AllowGuestUpload {
			writeAppErr(w, http.StatusUnauthorized, "请先登录")
			return
		}
		writeAppErr(w, http.StatusForbidden, errURLForbidden.Error())
		return
	}

	var req struct {
		URL            string `json:"url"`
		StrategyID     int64  `json:"strategy_id"`
		AlbumID        int64  `json:"album_id"`
		Visibility     string `json:"visibility"`
		ConvertWebP    *bool  `json:"convert_webp"`
		Watermark      *bool  `json:"watermark"`
		CaptchaID      string `json:"captcha_id"`
		CaptchaCode    string `json:"captcha_code"`
		TurnstileToken string `json:"turnstile_token"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<10))
	if err != nil || json.Unmarshal(body, &req) != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}

	ip := s.network(r).client.IP
	if (u == nil || u.Role != "admin") && isIPBlocked(ip, cfg.BlockedIPs) {
		writeAppErr(w, http.StatusForbidden, "当前 IP 已被管理员限制上传")
		return
	}
	if u == nil {
		if err := s.checkGuestLimit(ip, cfg); err != nil {
			writeAppErr(w, imageUploadStatus(err), err.Error())
			return
		}
		if err := s.verifyCaptchaIfNeeded(r.Context(), cfg, cfg.CaptchaOnGuestUpload, req.CaptchaID, req.CaptchaCode, req.TurnstileToken, ip); err != nil {
			writeAppErr(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		current, err := s.store.GetUserByID(u.ID)
		if err != nil || current.Status != "active" {
			writeAppErr(w, http.StatusUnauthorized, "账号不可用")
			return
		}
		u = current
		if current.QuotaBytes > 0 && current.UsedBytes >= current.QuotaBytes {
			writeAppErr(w, http.StatusBadRequest, "您的存储配额已满，请清理旧图或联系管理员扩容")
			return
		}
	}

	vis := req.Visibility
	if vis != "private" {
		vis = "public"
	}
	if u == nil && vis == "private" {
		writeAppErr(w, http.StatusBadRequest, "游客仅可上传公开图片，请登录后上传私有图片")
		return
	}

	release, err := tryImageIO(r.Context(), s.imageGate().receiving)
	if err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	defer release()

	progress := s.imageGate().trackUpload(u, r.Header.Get("X-Upload-Id"))
	defer progress("")

	maxBytes := uploadByteLimit(cfg, u)
	if u == nil {
		if err := s.guestFetch.take(ip, cfg); err != nil {
			writeAppErr(w, imageUploadStatus(err), err.Error())
			return
		}
	} else if u.QuotaBytes > 0 {
		maxBytes = min(maxBytes, u.QuotaBytes-u.UsedBytes)
	}
	fetched, err := s.fetchRemoteImage(r.Context(), req.URL, maxBytes, s.blockedFetchHosts(cfg, r.Host))
	if err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	defer fetched.Close()

	img, err := s.processUpload(r.Context(), s.baseURL(r), ip, u, fetched.filename, nil, fetched.file, fetched.size, UploadOverrides{
		fetched:     true,
		progress:    progress,
		StrategyID:  req.StrategyID,
		AlbumID:     req.AlbumID,
		Visibility:  vis,
		ConvertWebP: req.ConvertWebP,
		Watermark:   req.Watermark,
	})
	if err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	writeAppOK(w, img)
}

func (s *Server) handleTelegramURLFetch(ctx context.Context, account db.TGAccount, u *model.User, rawURL string, albumID int64, wantOriginal bool) (*model.Image, error) {
	cfg, readErr := s.store.ReadSettings()
	if readErr != nil {
		return nil, tgbot.ErrUploadBusy
	}
	if u == nil {
		return nil, tgbot.ErrURLForbidden
	}
	u, readErr = s.store.GetUserByID(u.ID)
	if readErr != nil {
		return nil, tgbot.ErrUploadBusy
	}
	if u.Status != "active" || !cfg.AllowsURLFetch(u) {
		return nil, tgbot.ErrURLForbidden
	}

	release, err := tryImageIO(ctx, s.imageGate().receiving)
	if err != nil {
		s.observeImageUploadFailure(err)
		return nil, tgbot.ErrUploadBusy
	}
	defer release()

	maxBytes := uploadByteLimit(cfg, u)
	if u.QuotaBytes > 0 {
		if u.UsedBytes >= u.QuotaBytes {
			return nil, imaging.ErrImageLimit
		}
		maxBytes = min(maxBytes, u.QuotaBytes-u.UsedBytes)
	}
	fetched, err := s.fetchRemoteImage(ctx, rawURL, maxBytes, s.blockedFetchHosts(cfg, ""))
	if err != nil {
		s.observeImageUploadFailure(err)
		return nil, mapTGURLFetchErr(err)
	}
	defer fetched.Close()

	convertWebP := true
	if wantOriginal && CanUploadOriginal(u, cfg) {
		convertWebP = false
	}
	base, _ := siteurl.Normalize(cfg.SiteURL)
	img, err := s.processUpload(ctx, base, "telegram", u, fetched.filename, nil, fetched.file, fetched.size, UploadOverrides{
		fetched:     true,
		tgAccount:   &account,
		AlbumID:     albumID,
		Visibility:  "public",
		ConvertWebP: &convertWebP,
	})
	if err != nil {
		s.observeImageUploadFailure(err)
		if imageUploadStatus(err) == http.StatusServiceUnavailable {
			return nil, tgbot.ErrUploadBusy
		}
		return nil, err
	}
	return img, nil
}

func mapTGURLFetchErr(err error) error {
	switch {
	case errors.Is(err, errURLInvalid):
		return tgbot.ErrURLInvalid
	case errors.Is(err, errURLBlocked):
		return tgbot.ErrURLBlocked
	case errors.Is(err, errURLNotImage):
		return tgbot.ErrURLNotImage
	case errors.Is(err, errURLNoOGImage):
		return tgbot.ErrURLNoOGImage
	case errors.Is(err, errURLForbidden):
		return tgbot.ErrURLForbidden
	case errors.Is(err, imaging.ErrImageLimit):
		return imaging.ErrImageLimit
	case errors.Is(err, errImageBusy), errors.Is(err, context.DeadlineExceeded):
		return tgbot.ErrUploadBusy
	default:
		return tgbot.ErrURLFetchFailed
	}
}
