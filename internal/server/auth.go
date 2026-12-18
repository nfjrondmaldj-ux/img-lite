package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/model"
	"img-lite/internal/security"
	"img-lite/internal/storage"
	"img-lite/internal/tgbot"
)

type Server struct {
	store      *db.Store
	webFS      fs.FS
	captcha    *security.CaptchaManager
	emailCodes *security.EmailCodeManager
	tgBot      *tgbot.Manager
	rateMu     sync.Mutex
	loginFail  map[string][]int64
	uploadOnce sync.Once
	uploadGate *imageAdmission
}

func New(store *db.Store, webFS fs.FS) *Server {
	s := &Server{
		store:      store,
		webFS:      webFS,
		captcha:    security.NewCaptchaManager(),
		emailCodes: security.NewEmailCodeManager(),
		loginFail:  make(map[string][]int64),
	}
	s.tgBot = tgbot.NewManager(
		store,
		func(ctx context.Context, u *model.User, filename string, raw []byte, albumID int64, wantOriginal bool) (*model.Image, error) {
			convertWebP := true
			if wantOriginal && CanUploadOriginal(u, s.store.GetSettings()) {
				convertWebP = false
			}
			base := strings.TrimRight(strings.TrimSpace(s.store.GetSettings().SiteURL), "/")
			return s.HandleBytesUpload(ctx, base, "telegram", u, filename, raw, UploadOverrides{
				AlbumID:     albumID,
				Visibility:  "public",
				ConvertWebP: &convertWebP,
			})
		},
		func(ctx context.Context, u *model.User, key string) error {
			n, err := s.DeleteImagesAndFiles(ctx, []string{key}, u)
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("图片不存在或无权删除")
			}
			return nil
		},
		func(u *model.User, key string) (string, error) {
			img, err := s.store.GetImageByKey(key)
			if err != nil || (img.UserID != u.ID && u.Role != "admin") {
				return "", fmt.Errorf("图片不存在")
			}
			nextVis := "private"
			if img.Visibility == "private" {
				nextVis = "public"
			}
			if err := s.store.BatchUpdateImages([]string{key}, u.ID, u.Role == "admin", nil, &nextVis); err != nil {
				return "", err
			}
			return nextVis, nil
		},
		func(u *model.User) bool {
			return CanUploadOriginal(u, s.store.GetSettings())
		},
	)

	cfg := store.GetSettings()
	s.tgBot.SyncConfig(cfg.TGBotEnabled, cfg.TGBotToken)
	go s.guestExpiryWorker()
	return s
}

func (s *Server) guestExpiryWorker() {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		s.purgeExpiredGuestImages()
		<-ticker.C
	}
}

func (s *Server) purgeExpiredGuestImages() {
	cfg := s.store.GetSettings()
	if cfg.GuestExpireDays <= 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(cfg.GuestExpireDays) * 24 * time.Hour).Unix()
	expired, err := s.store.PopExpiredGuestImages(cutoff)
	if err != nil || len(expired) == 0 {
		return
	}
	sts, _ := s.store.ListStrategies(true)
	stMap := make(map[int64]model.Strategy, len(sts))
	for _, st := range sts {
		stMap[st.ID] = st
	}
	thumbsDir := filepath.Join(s.store.DataDir(), "thumbs")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, img := range expired {
		_ = os.Remove(filepath.Join(thumbsDir, img.Key+".webp"))
		if st, ok := stMap[img.StrategyID]; ok {
			if drv, err := storage.NewDriver(st, s.store.DataDir()); err == nil {
				_ = drv.Delete(ctx, img.StoredPath)
			}
		}
	}
	log.Printf("已自动清理过期游客图片: %d 张", len(expired))
}

func isIPBlocked(ip, blockedList string) bool {
	ip = strings.TrimSpace(ip)
	blockedList = strings.TrimSpace(blockedList)
	if ip == "" || blockedList == "" {
		return false
	}
	parsedIP := net.ParseIP(ip)
	rules := strings.FieldsFunc(blockedList, func(c rune) bool {
		return c == '\n' || c == '\r' || c == ',' || c == ';' || c == ' '
	})
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if rule == ip {
			return true
		}
		if parsedIP != nil && strings.Contains(rule, "/") {
			if _, cidr, err := net.ParseCIDR(rule); err == nil && cidr.Contains(parsedIP) {
				return true
			}
		}
	}
	return false
}

func (s *Server) verifyCaptchaIfNeeded(ctx context.Context, cfg model.SystemSettings, enabled bool, captchaID, captchaCode, turnstileToken, ip string) error {
	if !enabled || cfg.CaptchaProvider == "" || cfg.CaptchaProvider == "off" {
		return nil
	}
	if cfg.CaptchaProvider == "turnstile" {
		return security.VerifyTurnstile(ctx, cfg.TurnstileSecretKey, turnstileToken, ip)
	}
	if !s.captcha.VerifyBuiltin(captchaID, captchaCode) {
		return fmt.Errorf("图形验证码错误或已过期，请点击刷新重试")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAppOK(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"data": data,
	})
}

func writeAppErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"ok":      false,
		"message": msg,
	})
}

func clientIP(r *http.Request) string {
	for _, hdr := range []string{"CF-Connecting-IP", "X-Real-IP", "X-Forwarded-For"} {
		v := strings.TrimSpace(r.Header.Get(hdr))
		if v != "" {
			if idx := strings.IndexByte(v, ','); idx > 0 {
				v = strings.TrimSpace(v[:idx])
			}
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) baseURL(r *http.Request) string {
	cfg := s.store.GetSettings()
	if u := strings.TrimRight(strings.TrimSpace(cfg.SiteURL), "/"); u != "" {
		return u
	}
	if r == nil {
		return ""
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	if idx := strings.IndexByte(proto, ','); idx > 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return fmt.Sprintf("%s://%s", proto, r.Host)
}

func (s *Server) signPayload(payload string) string {
	mac := hmac.New(sha256.New, []byte(s.store.Boot().SecretKey))
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sig
}

func (s *Server) verifyPayload(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(s.store.Boot().SecretKey))
	mac.Write(raw)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(parts[1])) {
		return "", false
	}
	return string(raw), true
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, userID int64) {
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	token := s.signPayload(fmt.Sprintf("uid:%d:%d", userID, exp))
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     "imglite_sess",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   30 * 24 * 3600,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "imglite_sess",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
}

func (s *Server) currentUser(r *http.Request) *model.User {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		rawTok := strings.TrimSpace(auth[7:])
		if u, err := s.store.AuthAPIToken(rawTok); err == nil {
			return u
		}
	}

	c, err := r.Cookie("imglite_sess")
	if err != nil || c.Value == "" {
		return nil
	}
	payload, ok := s.verifyPayload(c.Value)
	if !ok {
		return nil
	}
	segs := strings.Split(payload, ":")
	if len(segs) != 3 || segs[0] != "uid" {
		return nil
	}
	uid, err1 := strconv.ParseInt(segs[1], 10, 64)
	exp, err2 := strconv.ParseInt(segs[2], 10, 64)
	if err1 != nil || err2 != nil || time.Now().Unix() > exp {
		return nil
	}
	u, err := s.store.GetUserByID(uid)
	if err != nil || u.Status != "active" {
		return nil
	}
	return u
}

func (s *Server) setShareUnlockCookie(w http.ResponseWriter, r *http.Request, code string, albumID int64) {
	exp := time.Now().Add(24 * time.Hour).Unix()
	tok := s.signPayload(fmt.Sprintf("share:%s:%d:%d", code, albumID, exp))
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     "imglite_sh_" + code,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   24 * 3600,
	})
}

func (s *Server) isShareUnlocked(r *http.Request, code string, albumID int64) bool {
	c, err := r.Cookie("imglite_sh_" + code)
	if err != nil || c.Value == "" {
		return false
	}
	payload, ok := s.verifyPayload(c.Value)
	if !ok {
		return false
	}
	segs := strings.Split(payload, ":")
	if len(segs) != 4 || segs[0] != "share" || segs[1] != code {
		return false
	}
	aid, _ := strconv.ParseInt(segs[2], 10, 64)
	exp, _ := strconv.ParseInt(segs[3], 10, 64)
	return aid == albumID && time.Now().Unix() <= exp
}

func (s *Server) hasAnyShareUnlockForAlbum(r *http.Request, albumID int64) bool {
	if albumID <= 0 {
		return false
	}
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, "imglite_sh_") {
			continue
		}
		payload, ok := s.verifyPayload(c.Value)
		if !ok {
			continue
		}
		segs := strings.Split(payload, ":")
		if len(segs) != 4 || segs[0] != "share" {
			continue
		}
		aid, _ := strconv.ParseInt(segs[2], 10, 64)
		exp, _ := strconv.ParseInt(segs[3], 10, 64)
		if aid == albumID && time.Now().Unix() <= exp {
			return true
		}
	}
	return false
}

func (s *Server) checkLoginRateLimit(ip string) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	cutoff := time.Now().Unix() - 600
	valid := []int64{}
	for _, ts := range s.loginFail[ip] {
		if ts > cutoff {
			valid = append(valid, ts)
		}
	}
	s.loginFail[ip] = valid
	return len(valid) < 8
}

func (s *Server) recordLoginFailure(ip string) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	s.loginFail[ip] = append(s.loginFail[ip], time.Now().Unix())
}

func (s *Server) clearLoginFailures(ip string) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	delete(s.loginFail, ip)
}
