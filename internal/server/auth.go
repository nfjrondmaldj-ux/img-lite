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
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"img-lite/internal/clientip"
	"img-lite/internal/db"
	"img-lite/internal/model"
	"img-lite/internal/security"
	"img-lite/internal/siteurl"
	"img-lite/internal/storage"
	"img-lite/internal/tgbot"
)

type Server struct {
	settingsMu  sync.Mutex // serialize settings read-modify-write in this instance
	instanceID  string
	proxyOnce   sync.Once
	resolver    *clientip.Resolver
	proxyUpdate sync.Mutex
	store       *db.Store
	webFS       fs.FS
	captcha     *security.CaptchaManager
	emailCodes  *security.EmailCodeManager
	tgBot       *tgbot.Manager
	rateMu      sync.Mutex
	loginFail   map[string][]int64
	guestFetch  guestFetchLimiter
	uploadOnce      sync.Once
	uploadGate      *imageAdmission
	remoteIPAllowed func(netip.Addr) bool
	remoteLookup    func(context.Context, string) ([]netip.Addr, error)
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
		func(ctx context.Context, account db.TGAccount, u *model.User, filename string, raw []byte, albumID int64, wantOriginal bool) (*model.Image, error) {
			convertWebP := true
			if wantOriginal && CanUploadOriginal(u, s.store.GetSettings()) {
				convertWebP = false
			}
			base, _ := siteurl.Normalize(s.store.GetSettings().SiteURL)
			img, err := s.HandleBytesUpload(ctx, base, "telegram", u, filename, raw, UploadOverrides{
				tgAccount:   &account,
				AlbumID:     albumID,
				Visibility:  "public",
				ConvertWebP: &convertWebP,
			})
			if err != nil && imageUploadStatus(err) == http.StatusServiceUnavailable {
				return nil, tgbot.ErrUploadBusy
			}
			return img, err
		},
		func(ctx context.Context, account db.TGAccount, key string) error {
			query, cancel := context.WithTimeout(ctx, 3*time.Second)
			img, err := s.store.DeleteTGImage(query, account, key)
			cancel()
			if err != nil {
				return err
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			s.cleanupDeletedImages(cleanup, []model.Image{img})
			return nil
		},
		func(ctx context.Context, account db.TGAccount, key string) (string, error) {
			img, err := s.store.ToggleTGImage(ctx, account, key)
			if err != nil {
				return "", err
			}
			if img.Visibility == "private" {
				s.noteImages("private", []model.Image{img})
			}
			return img.Visibility, nil
		},
		func(u *model.User) bool {
			return CanUploadOriginal(u, s.store.GetSettings())
		},
		s.telegramUploadStatus,
	)
	s.tgBot.SetURLFetch(
		s.handleTelegramURLFetch,
		func(u *model.User) bool {
			return s.store.GetSettings().AllowsURLFetch(u)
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
	s.noteImages("expired", expired)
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
		if rule == ip || (parsedIP != nil && parsedIP.Equal(net.ParseIP(rule))) {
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

func (s *Server) verifyGuestUpload(r *http.Request, cfg model.SystemSettings, u *model.User) error {
	if u != nil || !cfg.CaptchaOnGuestUpload {
		return nil
	}
	return s.verifyCaptchaIfNeeded(r.Context(), cfg, true,
		r.FormValue("captcha_id"), r.FormValue("captcha_code"), r.FormValue("turnstile_token"), s.network(r).client.IP)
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
	secure := s.network(r).secure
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

// Guest uploads must be intentional. A rejected credential must not silently
// change ownership to a guest, or fall back from an explicit token to a cookie.
func (s *Server) uploadIdentity(r *http.Request) (user *model.User, anonymous bool) {
	if values := r.Header.Values("Authorization"); len(values) > 0 {
		if len(values) != 1 {
			return nil, false
		}
		auth := strings.TrimSpace(values[0])
		if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			return nil, false
		}
		u, err := s.store.AuthAPIToken(strings.TrimSpace(auth[7:]))
		if err != nil {
			return nil, false
		}
		return u, false
	}
	// net/http can skip a malformed cookie. Count session fields before
	// parsing so an unreadable or ambiguous session is never a guest.
	seen := false
	for _, line := range r.Header.Values("Cookie") {
		for field := range strings.SplitSeq(line, ";") {
			name, _, _ := strings.Cut(field, "=")
			if strings.TrimSpace(name) != "imglite_sess" {
				continue
			}
			if seen {
				return nil, false
			}
			seen = true
		}
	}
	if !seen {
		return nil, true
	}
	return s.cookieUser(r), false
}

func (s *Server) currentUser(r *http.Request) *model.User {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		rawTok := strings.TrimSpace(auth[7:])
		if u, err := s.store.AuthAPIToken(rawTok); err == nil {
			return u
		}
	}
	return s.cookieUser(r)
}

func (s *Server) cookieUser(r *http.Request) *model.User {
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
	secure := s.network(r).secure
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
		if len(segs) != 4 || segs[0] != "share" || c.Name != "imglite_sh_"+segs[1] {
			continue
		}
		aid, aidErr := strconv.ParseInt(segs[2], 10, 64)
		exp, expErr := strconv.ParseInt(segs[3], 10, 64)
		now := time.Now().Unix()
		if aidErr != nil || expErr != nil || aid != albumID || now > exp {
			continue
		}
		// A signed cookie can outlive the share that granted access.
		sh, err := s.store.GetAlbumShareByCode(segs[1])
		if err == nil && sh.Code == segs[1] && sh.AlbumID == albumID && (sh.ExpiresAt == 0 || now <= sh.ExpiresAt) {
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
