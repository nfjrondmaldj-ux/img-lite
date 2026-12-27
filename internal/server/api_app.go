package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
	"img-lite/internal/security"
	"img-lite/internal/siteurl"
	"img-lite/internal/storage"
)

// GET /api/app/bootstrap
func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	initOK, err := s.store.IsInitialized()
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cfg := s.store.GetSettings()
	u, anonymous := s.uploadIdentity(r)

	var pubStrategies []map[string]any
	if u != nil || (anonymous && cfg.AllowGuestUpload) {
		isAdmin := u != nil && u.Role == "admin"
		sts, _ := s.store.ListStrategies(isAdmin)
		for _, st := range sts {
			pubStrategies = append(pubStrategies, map[string]any{
				"id":         st.ID,
				"name":       st.Name,
				"driver":     st.Driver,
				"is_default": st.IsDefault,
			})
		}
	}

	maxMB := uploadByteLimit(cfg, u) >> 20
	tgRunning, tgBotName, _ := s.tgBot.Status()

	writeAppOK(w, map[string]any{
		"initialized":             initOK,
		"site_base_url":           s.baseURL(r),
		"site_name":               cfg.SiteName,
		"allow_guest_upload":      cfg.AllowGuestUpload,
		"allow_register":          cfg.AllowRegister,
		"require_invite":          cfg.RequireInvite,
		"max_upload_size_mb":      maxMB,
		"convert_to_webp":         cfg.ConvertToWebP,
		"watermark_enabled":       cfg.WatermarkEnabled,
		"can_upload_original":     CanUploadOriginal(u, cfg),
		"can_url_fetch":           cfg.AllowsURLFetch(u),
		"url_fetch_policy":        cfg.URLFetchPolicy,
		"captcha_provider":        cfg.CaptchaProvider,
		"captcha_on_register":     cfg.CaptchaOnRegister,
		"captcha_on_guest_upload": cfg.CaptchaOnGuestUpload,
		"turnstile_site_key":      cfg.TurnstileSiteKey,
		"email_verify_required":   cfg.EmailVerifyRequired,
		"tg_bot_enabled":          cfg.TGBotEnabled && tgRunning,
		"tg_bot_username":         tgBotName,
		"session_invalid":         u == nil && !anonymous,
		"user":                    u,
		"strategies":              pubStrategies,
	})
}

// GET /api/app/captcha
func (s *Server) handleGetCaptcha(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, imageURL := s.captcha.GenerateBuiltin()
	if id == "" {
		writeAppErr(w, http.StatusInternalServerError, "无法生成图形验证码，请重试")
		return
	}
	writeAppOK(w, map[string]any{
		"captcha_id": id,
		"image_url":  imageURL,
	})
}

// POST /api/app/register/send-code
func (s *Server) handleSendRegisterCode(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetSettings()
	if !cfg.EmailVerifyRequired {
		writeAppErr(w, http.StatusBadRequest, "当前未启用邮箱验证码功能")
		return
	}
	var req struct {
		Email          string `json:"email"`
		CaptchaID      string `json:"captcha_id"`
		CaptchaCode    string `json:"captcha_code"`
		TurnstileToken string `json:"turnstile_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	ip := s.network(r).client.IP
	if isIPBlocked(ip, cfg.BlockedIPs) {
		writeAppErr(w, http.StatusForbidden, "当前 IP 已被限制操作")
		return
	}

	// Always require human verification before sending an email to prevent SMTP mail-bombing!
	needCap := cfg.CaptchaProvider != "" && cfg.CaptchaProvider != "off"
	if err := s.verifyCaptchaIfNeeded(r.Context(), cfg, needCap, req.CaptchaID, req.CaptchaCode, req.TurnstileToken, ip); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := security.CheckEmailDomainAllowed(req.Email, cfg.EmailAllowedDomains); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}

	code, err := s.emailCodes.PrepareCode(req.Email, ip)
	if err != nil {
		writeAppErr(w, http.StatusTooManyRequests, err.Error())
		return
	}

	subject := fmt.Sprintf("【%s】账号注册验证码", cfg.SiteName)
	body := fmt.Sprintf(
		`<div style="font-family:sans-serif;max-width:480px;margin:20px auto;padding:24px;border:1px solid #e2e8f0;border-radius:12px;">
			<h2 style="margin:0 0 12px;color:#1e293b;">%s 注册验证</h2>
			<p style="color:#475569;font-size:14px;">您的 6 位邮箱验证码为（10 分钟内有效）：</p>
			<div style="font-size:28px;font-weight:bold;letter-spacing:6px;color:#4f46e5;padding:12px 0;">%s</div>
			<p style="color:#94a3b8;font-size:12px;margin-top:16px;">如非本人操作，请忽略此邮件。</p>
		</div>`,
		html.EscapeString(cfg.SiteName), code,
	)

	if err := security.SendSMTPMail(cfg, req.Email, subject, body); err != nil {
		writeAppErr(w, http.StatusInternalServerError, "发送验证码邮件失败: "+err.Error())
		return
	}
	writeAppOK(w, map[string]any{"sent": true})
}

// POST /api/app/setup
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	initOK, err := s.store.IsInitialized()
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if initOK {
		writeAppErr(w, http.StatusForbidden, "系统已完成初始化，禁止重复调用")
		return
	}

	var req struct {
		SiteName string `json:"site_name"`
		SiteURL  string `json:"site_url"`
		Username string `json:"username"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "请求参数格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Email = strings.TrimSpace(req.Email)
	req.SiteURL, err = siteurl.Normalize(req.SiteURL)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, "主站地址无效，请填写 HTTP(S) 源地址或留空")
		return
	}
	if len(req.Username) < 2 || !strings.Contains(req.Email, "@") || len(req.Password) < 6 {
		writeAppErr(w, http.StatusBadRequest, "请填写有效用户名、邮箱及至少 6 位密码")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	u, err := s.store.CreateUser(req.Username, req.Email, string(hash), "admin", 0, false)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, "创建管理员失败: "+err.Error())
		return
	}

	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	cfg, snapshot, err := s.store.ReadSettingsForUpdate(r.Context())
	if err != nil {
		writeAppErr(w, 500, "无法读取站点配置")
		return
	}
	if strings.TrimSpace(req.SiteName) != "" {
		cfg.SiteName = strings.TrimSpace(req.SiteName)
	}
	cfg.SiteURL = req.SiteURL
	if err := s.store.SaveSettings(r.Context(), snapshot, cfg); err != nil {
		writeAppErr(w, 500, "管理员已创建，站点配置未保存，请登录后重新设置")
		return
	}

	s.setSessionCookie(w, r, u.ID)
	writeAppOK(w, map[string]any{"user": u})
}

// POST /api/app/login
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.network(r).client.IP
	if !s.checkLoginRateLimit(ip) {
		writeAppErr(w, http.StatusTooManyRequests, "密码错误次数过多，请 10 分钟后再试")
		return
	}
	var req struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数解析错误")
		return
	}
	u, err := s.store.GetUserByLogin(req.Login)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)) != nil {
		s.recordLoginFailure(ip)
		writeAppErr(w, http.StatusUnauthorized, "用户名/邮箱或密码错误")
		return
	}
	if u.Status != "active" {
		writeAppErr(w, http.StatusForbidden, "该账号已被管理员停用")
		return
	}
	s.clearLoginFailures(ip)
	s.setSessionCookie(w, r, u.ID)
	writeAppOK(w, map[string]any{"user": u})
}

// POST /api/app/logout
func (s *Server) handleLogout(w http.ResponseWriter, _ *http.Request) {
	s.clearSessionCookie(w)
	writeAppOK(w, map[string]any{})
}

// POST /api/app/register
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetSettings()
	ip := s.network(r).client.IP
	if isIPBlocked(ip, cfg.BlockedIPs) {
		writeAppErr(w, http.StatusForbidden, "当前 IP 已被禁止注册")
		return
	}

	var req struct {
		Username       string `json:"username"`
		Email          string `json:"email"`
		Password       string `json:"password"`
		InviteCode     string `json:"invite_code"`
		EmailCode      string `json:"email_code"`
		CaptchaID      string `json:"captcha_id"`
		CaptchaCode    string `json:"captcha_code"`
		TurnstileToken string `json:"turnstile_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}

	req.InviteCode = strings.TrimSpace(req.InviteCode)
	if !cfg.AllowRegister && req.InviteCode == "" {
		writeAppErr(w, http.StatusForbidden, "当前未开放自由注册，请使用邀请码注册")
		return
	}
	if cfg.RequireInvite && req.InviteCode == "" {
		writeAppErr(w, http.StatusBadRequest, "请输入邀请码")
		return
	}
	if len(strings.TrimSpace(req.Username)) < 2 || !strings.Contains(req.Email, "@") || len(req.Password) < 6 {
		writeAppErr(w, http.StatusBadRequest, "用户名、邮箱格式无效或密码不足 6 位")
		return
	}

	if err := security.CheckEmailDomainAllowed(req.Email, cfg.EmailAllowedDomains); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if cfg.EmailVerifyRequired {
		if !s.emailCodes.VerifyCode(req.Email, req.EmailCode) {
			writeAppErr(w, http.StatusBadRequest, "邮箱验证码错误或已过期")
			return
		}
	} else {
		// When email code wasn't used (which already consumed captcha), verify captcha on register submit
		if err := s.verifyCaptchaIfNeeded(r.Context(), cfg, cfg.CaptchaOnRegister, req.CaptchaID, req.CaptchaCode, req.TurnstileToken, ip); err != nil {
			writeAppErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	quota := cfg.DefaultQuotaMB * 1024 * 1024
	if req.InviteCode != "" {
		q, err := s.store.ConsumeInvite(req.InviteCode)
		if err != nil {
			writeAppErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if q > 0 {
			quota = q
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	u, err := s.store.CreateUser(req.Username, req.Email, string(hash), "user", quota, false)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, "注册失败（用户名或邮箱已存在）")
		return
	}
	s.setSessionCookie(w, r, u.ID)
	writeAppOK(w, map[string]any{"user": u})
}

// POST /api/app/upload
func (s *Server) handleAppUpload(w http.ResponseWriter, r *http.Request) {
	u, anonymous := s.uploadIdentity(r)
	cfg := s.store.GetSettings()
	if u == nil && (!anonymous || !cfg.AllowGuestUpload) {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	// Optional for older clients. This is an assertion about the owner the
	// browser selected, never a credential or a way to choose another owner.
	if values := r.Header.Values("X-Upload-Owner"); len(values) != 0 {
		owner := "guest"
		if u != nil {
			owner = strconv.FormatInt(u.ID, 10)
		}
		if len(values) != 1 || values[0] != owner {
			writeAppErr(w, http.StatusUnauthorized, "登录状态已变化，请刷新后重新选择图片")
			return
		}
	}
	release, err := tryImageIO(r.Context(), s.imageGate().receiving)
	if err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	defer release()
	progress := s.imageGate().trackUpload(u, r.Header.Get("X-Upload-Id"))
	defer progress("")
	if err := parseImageForm(w, r, uploadByteLimit(cfg, u)); err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), "上传表单无效或文件过大")
		return
	}
	defer r.MultipartForm.RemoveAll()

	if err := s.verifyGuestUpload(r, cfg, u); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}

	fh := firstImageFile(r)
	if fh == nil {
		writeAppErr(w, http.StatusBadRequest, "未接收到文件")
		return
	}

	stID, _ := strconv.ParseInt(r.FormValue("strategy_id"), 10, 64)
	alID, _ := strconv.ParseInt(r.FormValue("album_id"), 10, 64)
	vis := r.FormValue("visibility")
	if vis != "private" {
		vis = "public"
	}

	var webpPtr, wmPtr *bool
	if v := r.FormValue("convert_webp"); v == "true" || v == "false" {
		b := v == "true"
		webpPtr = &b
	}
	if v := r.FormValue("watermark"); v == "true" || v == "false" {
		b := v == "true"
		wmPtr = &b
	}

	img, err := s.handleCoreUpload(r.Context(), r, u, fh, UploadOverrides{
		progress:    progress,
		StrategyID:  stID,
		AlbumID:     alID,
		Visibility:  vis,
		ConvertWebP: webpPtr,
		Watermark:   wmPtr,
	})
	if err != nil {
		writeAppErr(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	writeAppOK(w, img)
}

// GET /api/app/stats
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	writeAppOK(w, s.store.GetStats(u))
}

// GET /api/app/images
func (s *Server) handleListImages(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	alID, _ := strconv.ParseInt(q.Get("album_id"), 10, 64)
	stID, _ := strconv.ParseInt(q.Get("strategy_id"), 10, 64)

	scope := "mine"
	var targetUID int64
	if u.Role == "admin" {
		switch q.Get("scope") {
		case "all":
			scope = "all"
		case "guest":
			scope = "guest"
		case "user":
			scope = "user"
			targetUID, _ = strconv.ParseInt(q.Get("user_id"), 10, 64)
		}
	}

	imgs, total, err := s.store.ListImages(db.ImageFilter{
		UserID:       u.ID,
		Scope:        scope,
		TargetUserID: targetUID,
		AlbumID:      alID,
		StrategyID:   stID,
		Visibility:   q.Get("visibility"),
		Keyword:      q.Get("keyword"),
		Page:         page,
		PerPage:      perPage,
	})
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	sts, _ := s.store.ListStrategies(true)
	stMap := make(map[int64]model.Strategy, len(sts))
	for _, st := range sts {
		stMap[st.ID] = st
	}
	for i := range imgs {
		// Hide uploader_ip from non-admin responses for privacy
		if u.Role != "admin" {
			imgs[i].UploaderIP = ""
		}
		s.PopulateImageLinks(r, &imgs[i], stMap)
	}

	writeAppOK(w, map[string]any{
		"items": imgs,
		"total": total,
		"page":  page,
	})
}

// PATCH /api/app/images/batch
func (s *Server) handleBatchImages(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		Keys       []string `json:"keys"`
		AlbumID    *int64   `json:"album_id"`
		Visibility *string  `json:"visibility"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Keys) == 0 {
		writeAppErr(w, http.StatusBadRequest, "请选择要操作的图片")
		return
	}
	if req.AlbumID != nil && *req.AlbumID > 0 {
		al, err := s.store.GetAlbum(*req.AlbumID)
		if err != nil || (al.UserID != u.ID && u.Role != "admin") {
			writeAppErr(w, http.StatusForbidden, "目标相册无效")
			return
		}
	}
	if err := s.batchImages(req.Keys, u, req.AlbumID, req.Visibility); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{"updated": len(req.Keys)})
}

// POST /api/app/images/delete
func (s *Server) handleDeleteImages(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Keys) == 0 {
		writeAppErr(w, http.StatusBadRequest, "请选择要删除的图片")
		return
	}
	n, err := s.DeleteImagesAndFiles(r.Context(), req.Keys, u)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{"deleted": n})
}

// Albums CRUD (Admin can inspect another user's albums via ?user_id=...)
func (s *Server) handleListAlbums(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	targetUID := u.ID
	if u.Role == "admin" {
		if qid, err := strconv.ParseInt(r.URL.Query().Get("user_id"), 10, 64); err == nil && qid > 0 {
			targetUID = qid
		}
	}
	list, err := s.store.ListAlbums(targetUID)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	base := s.baseURL(r)
	for i := range list {
		if list[i].CoverKey != "" {
			list[i].CoverThumb = base + "/t/" + list[i].CoverKey + ".webp"
		}
	}
	writeAppOK(w, list)
}

func (s *Server) handleCreateAlbum(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeAppErr(w, http.StatusBadRequest, "相册名称不能为空")
		return
	}
	al, err := s.store.CreateAlbum(u.ID, req.Name, req.Description)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, al)
}

func (s *Server) handleUpdateAlbum(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeAppErr(w, http.StatusBadRequest, "相册名称不能为空")
		return
	}
	if err := s.store.UpdateAlbum(id, u.ID, req.Name, req.Description); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

func (s *Server) handleDeleteAlbum(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteAlbum(id, u.ID, u.Role == "admin"); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

// Album Shares
func (s *Server) handleListShares(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	list, err := s.store.ListAlbumShares(u.ID)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, list)
}

func (s *Server) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		AlbumID    int64  `json:"album_id"`
		Password   string `json:"password"`
		ExpireDays int    `json:"expire_days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AlbumID <= 0 {
		writeAppErr(w, http.StatusBadRequest, "请选择要分享的相册")
		return
	}
	al, err := s.store.GetAlbum(req.AlbumID)
	if err != nil || (al.UserID != u.ID && u.Role != "admin") {
		writeAppErr(w, http.StatusForbidden, "无权分享该相册")
		return
	}
	var passHash string
	if pw := strings.TrimSpace(req.Password); pw != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			writeAppErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		passHash = string(h)
	}
	var exp int64
	if req.ExpireDays > 0 {
		exp = time.Now().Add(time.Duration(req.ExpireDays) * 24 * time.Hour).Unix()
	}
	sh, err := s.store.CreateAlbumShare(req.AlbumID, u.ID, passHash, exp)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sh.AlbumName = al.Name
	writeAppOK(w, sh)
}

func (s *Server) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var code string
	_ = s.store.DB().QueryRow(`SELECT code FROM album_shares WHERE id = ? AND (user_id = ? OR ? = 1)`, id, u.ID, u.Role == "admin").Scan(&code)
	if err := s.store.DeleteAlbumShare(id, u.ID, u.Role == "admin"); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if code != "" {
		base := s.baseURL(nil)
		s.notePurge("share", []string{base + "/s/" + code, base + "/api/public/shares/" + code})
	}
	writeAppOK(w, map[string]any{})
}

// Public Share Gallery View & Password Unlock
func (s *Server) handlePublicGetShare(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	sh, err := s.store.GetAlbumShareByCode(code)
	if err != nil {
		writeAppErr(w, http.StatusNotFound, "该分享链接不存在或已被取消")
		return
	}
	if sh.ExpiresAt > 0 && time.Now().Unix() > sh.ExpiresAt {
		writeAppErr(w, http.StatusGone, "该分享链接已过期")
		return
	}
	al, err := s.store.GetAlbum(sh.AlbumID)
	if err != nil {
		writeAppErr(w, http.StatusNotFound, "相册已被移除")
		return
	}

	if sh.HasPassword && !s.isShareUnlocked(r, code, sh.AlbumID) {
		writeAppOK(w, map[string]any{
			"locked":     true,
			"album_name": al.Name,
			"code":       code,
		})
		return
	}

	if !sh.HasPassword {
		s.setShareUnlockCookie(w, r, code, sh.AlbumID)
	}
	s.store.IncrementShareViews(sh.ID)

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	imgs, total, err := s.store.ListImages(db.ImageFilter{
		UserID:  al.UserID,
		Scope:   "mine",
		AlbumID: sh.AlbumID,
		Page:    page,
		PerPage: 60,
	})
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sts, _ := s.store.ListStrategies(true)
	stMap := make(map[int64]model.Strategy, len(sts))
	for _, st := range sts {
		stMap[st.ID] = st
	}
	for i := range imgs {
		imgs[i].UploaderIP = ""
		s.PopulateImageLinks(r, &imgs[i], stMap)
	}

	writeAppOK(w, map[string]any{
		"locked":      false,
		"album_name":  al.Name,
		"description": al.Description,
		"total":       total,
		"items":       imgs,
	})
}

func (s *Server) handlePublicUnlockShare(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	sh, err := s.store.GetAlbumShareByCode(code)
	if err != nil {
		writeAppErr(w, http.StatusNotFound, "分享链接不存在")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if bcrypt.CompareHashAndPassword([]byte(sh.PasswordHash), []byte(req.Password)) != nil {
		writeAppErr(w, http.StatusUnauthorized, "访问密码错误")
		return
	}
	s.setShareUnlockCookie(w, r, code, sh.AlbumID)
	writeAppOK(w, map[string]any{"unlocked": true})
}

// Telegram Binding Endpoints for Authenticated Users
func (s *Server) handleCreateTGBindCode(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	running, botName, lastErr := s.tgBot.Status()
	if !running {
		msg := "管理员尚未开启 Telegram 机器人"
		if lastErr != "" {
			msg += " (" + lastErr + ")"
		}
		writeAppErr(w, http.StatusBadRequest, msg)
		return
	}
	code := s.tgBot.CreateBindCode(r.Context(), u.ID)
	if code == "" {
		writeAppErr(w, http.StatusServiceUnavailable, "暂时无法生成绑定口令，请刷新后重试")
		return
	}
	writeAppOK(w, map[string]any{
		"code":         code,
		"command":      "/bind " + code,
		"bot_username": botName,
		"expires_in":   300,
	})
}

func (s *Server) handleUnbindTG(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	if err := s.store.UnbindUserTelegram(u.ID); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{"unbound": true})
}

// API Tokens & ShareX .sxcu Export
func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	list, err := s.store.ListAPITokens(u.ID)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, list)
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	rawTok, item, err := s.store.CreateAPIToken(u.ID, req.Name)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	base := s.baseURL(r)
	var sxcu map[string]any
	if base != "" {
		sxcu = map[string]any{
			"Version":         "15.0.0",
			"Name":            s.store.GetSettings().SiteName,
			"DestinationType": "ImageUploader",
			"RequestMethod":   "POST",
			"RequestURL":      base + "/api/v1/upload",
			"Headers": map[string]string{
				"Authorization": "Bearer " + rawTok,
				"Accept":        "application/json",
			},
			"Body":         "MultipartFormData",
			"FileFormName": "file",
			"URL":          "{json:data.links.url}",
			"ThumbnailURL": "{json:data.links.thumbnail_url}",
			"ErrorMessage": "{json:message}",
		}
	}
	writeAppOK(w, map[string]any{
		"token": rawTok,
		"item":  item,
		"sxcu":  sxcu,
	})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteAPIToken(id, u.ID); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

// User Preferences & Password
func (s *Server) handleUpdatePreferences(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		Preferences struct {
			DefaultFormat *string `json:"default_format"`
			AutoCopy      *bool   `json:"auto_copy"`
			Theme         *string `json:"theme"`
		} `json:"preferences"`
		DefaultStrategyID *int64 `json:"default_strategy_id"`
		TGDefaultOriginal *bool  `json:"tg_default_original"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数格式错误")
		return
	}
	patch := make(map[string]any)
	if req.Preferences.DefaultFormat != nil {
		patch["default_format"] = *req.Preferences.DefaultFormat
	}
	if req.Preferences.AutoCopy != nil {
		patch["auto_copy"] = *req.Preferences.AutoCopy
	}
	if req.Preferences.Theme != nil {
		patch["theme"] = *req.Preferences.Theme
	}
	// Old upload forms resent the whole nested preferences object. Only an
	// explicit mode choice may update this separate field.
	if req.TGDefaultOriginal != nil {
		patch["tg_default_original"] = *req.TGDefaultOriginal
	}
	if err := s.store.UpdateUserPreferences(r.Context(), u.ID, patch, req.DefaultStrategyID); err != nil {
		writeAppErr(w, http.StatusInternalServerError, "无法保存偏好")
		return
	}
	updated, err := s.store.GetUserByID(u.ID)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, "无法确认已保存的偏好，请刷新核对")
		return
	}
	writeAppOK(w, updated)
}

func (s *Server) handleUpdatePassword(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.NewPassword) < 6 {
		writeAppErr(w, http.StatusBadRequest, "新密码至少需要 6 位")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.OldPassword)) != nil {
		writeAppErr(w, http.StatusBadRequest, "当前密码不正确")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.store.UpdateUserPassword(u.ID, string(hash)); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

// ======================== ADMIN ENDPOINTS ========================

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) *model.User {
	u := s.currentUser(r)
	if u == nil {
		writeAppErr(w, http.StatusUnauthorized, "请先登录")
		return nil
	}
	if u.Role != "admin" {
		writeAppErr(w, http.StatusForbidden, "需要管理员权限")
		return nil
	}
	return u
}

// GET /api/app/admin/gallery-users
func (s *Server) handleAdminGalleryUsers(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	users, _ := s.store.ListUsers()
	guestCnt := s.store.GuestImageCount()
	items := make([]map[string]any, 0, len(users))
	for _, u := range users {
		items = append(items, map[string]any{
			"id":          u.ID,
			"username":    u.Username,
			"role":        u.Role,
			"image_count": u.ImageCount,
		})
	}
	writeAppOK(w, map[string]any{
		"users":       items,
		"guest_count": guestCnt,
	})
}

// POST /api/app/admin/block-ip
func (s *Server) handleAdminBlockIP(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var req struct {
		IP string `json:"ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	ip := strings.TrimSpace(req.IP)
	if ip == "" || ip == "telegram" {
		writeAppErr(w, http.StatusBadRequest, "无效的 IP 地址")
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	cfg, snapshot, err := s.store.ReadSettingsForUpdate(r.Context())
	if err != nil {
		writeAppErr(w, 500, "无法读取站点配置")
		return
	}
	if !isIPBlocked(ip, cfg.BlockedIPs) {
		if strings.TrimSpace(cfg.BlockedIPs) == "" {
			cfg.BlockedIPs = ip
		} else {
			cfg.BlockedIPs = strings.TrimSpace(cfg.BlockedIPs) + "\n" + ip
		}
		if err := s.store.SaveSettings(r.Context(), snapshot, cfg); err != nil {
			writeSettingsSaveError(w, err)
			return
		}
	}
	writeAppOK(w, map[string]any{"blocked_ip": ip})
}

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	cfg, err := s.store.ReadSettings()
	if err != nil {
		writeAppErr(w, 500, "无法读取站点配置")
		return
	}
	cfg.MaxUploadSizeMB = uploadByteLimit(cfg, &model.User{}) >> 20
	cfg.GuestMaxUploadMB = uploadByteLimit(cfg, nil) >> 20
	_, hasLogoErr := os.Stat(filepath.Join(s.store.DataDir(), "watermark.png"))
	tgRunning, tgBotName, tgErr := s.tgBot.Status()
	writeAppOK(w, map[string]any{
		"settings":           cfg,
		"network_revision":   s.networkRevision(cfg),
		"has_watermark_logo": hasLogoErr == nil,
		"tg_status": map[string]any{
			"running":      tgRunning,
			"bot_username": tgBotName,
			"last_error":   tgErr,
		},
	})
}

func (s *Server) handleAdminSaveSettings(w http.ResponseWriter, r *http.Request) {
	actor := s.requireAdmin(w, r)
	if actor == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeAppErr(w, 400, "参数错误")
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	current, snapshot, err := s.store.ReadSettingsForUpdate(r.Context())
	if err != nil {
		writeAppErr(w, 500, "无法读取站点配置")
		return
	}
	// Decode into the current snapshot so partial saves cannot erase trust.
	req := struct {
		model.SystemSettings
		Revision    string          `json:"network_revision"`
		Verified    bool            `json:"image_domain_verified"`
		BotRevision *string         `json:"tg_bot_revision"`
		FetchPolicy json.RawMessage `json:"url_fetch_policy"`
	}{SystemSettings: current}
	// Match GET for legacy limits before applying explicitly submitted values.
	req.MaxUploadSizeMB = uploadByteLimit(current, &model.User{}) >> 20
	req.GuestMaxUploadMB = uploadByteLimit(current, nil) >> 20
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) || json.Unmarshal(body, &req) != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	cfg := req.SystemSettings
	cfg.ImageResources = current.ImageResources
	if (req.BotRevision != nil && *req.BotRevision != current.TGAdminEpoch) ||
		(req.BotRevision == nil && botConfigChanged(current, cfg)) {
		writeAppErr(w, 409, "机器人配置已变化或缺少版本号，请刷新页面后重新核对")
		return
	}
	preserveTGAdminPolicy(current, &cfg)
	if cfg.MaxUploadSizeMB < 1 || cfg.MaxUploadSizeMB > 100 || cfg.GuestMaxUploadMB < 1 || cfg.GuestMaxUploadMB > 100 {
		writeAppErr(w, 400, "单图大小请设置为 1 至 100 MiB")
		return
	}
	if req.FetchPolicy != nil {
		var policy string
		if json.Unmarshal(req.FetchPolicy, &policy) != nil || !validURLFetchPolicy(policy) {
			writeAppErr(w, 400, "无效的网络链接转存权限")
			return
		}
		cfg.URLFetchPolicy = policy
	}
	if err := validateNetwork(&cfg); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !domainOff(cfg.ImageDomainMode) && !hostMatches(r.Host, cfg.SiteURL) {
		writeAppErr(w, 400, "请从填写的主站地址登录后再设置图片域名，检查反代是否保留 Host")
		return
	}
	if err := checkDomainChange(current, cfg, req.Verified); err != nil {
		writeAppErr(w, 400, err.Error())
		return
	}
	before := s.networkRevision(current)
	after := s.networkRevision(cfg)
	if (before != after || req.Revision != "") && req.Revision != before {
		writeAppErr(w, http.StatusConflict, "代理或域名设置已变化或缺少版本号，请刷新页面后重新核对")
		return
	}
	if err := s.store.SaveSettingsAsAdmin(r.Context(), snapshot, cfg, actor.ID); err != nil {
		writeSettingsSaveError(w, err)
		return
	}
	if req.BotRevision != nil {
		s.tgBot.SyncConfig(cfg.TGBotEnabled, cfg.TGBotToken)
		// Give getMe ~400ms so UI gets fresh bot username immediately.
		if cfg.TGBotEnabled && strings.TrimSpace(cfg.TGBotToken) != "" {
			time.Sleep(450 * time.Millisecond)
		}
	}
	tgRunning, tgBotName, tgErr := s.tgBot.Status()
	writeAppOK(w, map[string]any{
		"settings":         cfg,
		"network_revision": after,
		"tg_status": map[string]any{
			"running":      tgRunning,
			"bot_username": tgBotName,
			"last_error":   tgErr,
		},
	})
}

func writeSettingsSaveError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrSettingsAdminRequired) {
		writeAppErr(w, 403, "需要当前管理员权限")
		return
	}
	if errors.Is(err, db.ErrSettingsChanged) {
		writeAppErr(w, 409, "站点配置已变化，请刷新后重新核对")
		return
	}
	writeAppErr(w, 500, "暂时无法保存站点配置")
}

// POST /api/app/admin/test-smtp
func (s *Server) handleAdminTestSMTP(w http.ResponseWriter, r *http.Request) {
	adm := s.requireAdmin(w, r)
	if adm == nil {
		return
	}
	var req struct {
		ToEmail  string               `json:"to_email"`
		Settings model.SystemSettings `json:"settings"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	to := strings.TrimSpace(req.ToEmail)
	if to == "" {
		to = adm.Email
	}
	if err := security.SendSMTPMail(req.Settings, to, "【"+req.Settings.SiteName+"】SMTP 发信连通性测试", "<p>恭喜！您的 Img-Lite 图床 SMTP 邮件服务配置测试成功。</p>"); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppOK(w, map[string]any{"message": "测试邮件已成功发送至 " + to})
}

// POST /api/app/admin/test-aimod
func (s *Server) handleAdminTestAIMod(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var cfg model.SystemSettings
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	// Force strict check during manual test so errors are surfaced clearly
	cfg.AIModFailOpen = false
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.NRGBA{R: 120, G: 180, B: 240, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	if err := security.CheckImageSafety(r.Context(), cfg, pngBuf.Bytes(), "image/png"); err != nil {
		writeAppErr(w, http.StatusBadRequest, "测试未通过: "+err.Error())
		return
	}
	writeAppOK(w, map[string]any{"message": "AI 多模态内容审核接口连通且响应正常！"})
}

func (s *Server) handleAdminUploadWatermarkLogo(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	release, err := tryImageIO(r.Context(), s.imageGate().receiving)
	if err != nil {
		writeAppErr(w, imageUploadStatus(err), err.Error())
		return
	}
	defer release()
	if err := parseLimitedForm(w, r, imaging.MaxWatermarkBytes+(64<<10)); err != nil {
		writeAppErr(w, imageUploadStatus(err), "无法读取水印表单或文件过大")
		return
	}
	defer r.MultipartForm.RemoveAll()
	f, _, err := r.FormFile("file")
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, "请上传 PNG 水印图标")
		return
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, imaging.MaxWatermarkBytes+1))
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	err = func() error {
		done, err := s.admitImage(r.Context())
		if err != nil {
			return err
		}
		defer done()
		_, err = imaging.DecodeWatermark(raw)
		if err != nil {
			return err
		}
		return r.Context().Err()
	}()
	if err != nil {
		writeAppErr(w, imageUploadStatus(err), err.Error())
		return
	}
	if err := replaceWatermark(s.store.DataDir(), raw); err != nil {
		writeAppErr(w, http.StatusInternalServerError, "无法保存水印文件")
		return
	}
	writeAppOK(w, map[string]any{"uploaded": true})
}

func replaceWatermark(dir string, raw []byte) error {
	tmp, err := os.CreateTemp(dir, ".watermark-*.png")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "watermark.png"))
}

// Admin Storage Strategies
func (s *Server) handleAdminListStrategies(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	list, err := s.store.ListStrategies(true)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, list)
}

func (s *Server) handleAdminSaveStrategy(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var st model.Strategy
	if err := json.NewDecoder(r.Body).Decode(&st); err != nil || strings.TrimSpace(st.Name) == "" {
		writeAppErr(w, http.StatusBadRequest, "请填写策略名称与配置")
		return
	}
	saved, err := s.store.SaveStrategy(st)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppOK(w, saved)
}

func (s *Server) handleAdminTestStrategy(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var st model.Strategy
	if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
		writeAppErr(w, http.StatusBadRequest, "配置解析失败")
		return
	}
	drv, err := storage.NewDriver(st, s.store.DataDir())
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := drv.Test(r.Context()); err != nil {
		writeAppErr(w, http.StatusBadRequest, "连通性读写测试失败: "+err.Error())
		return
	}
	writeAppOK(w, map[string]any{"message": "存储读写与删除测试全部通过！"})
}

func (s *Server) handleAdminDeleteStrategy(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteStrategy(id); err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

// Admin Users & Invites
func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.requireAdmin(w, r) == nil {
		return
	}
	list, err := s.store.ListAdminUsers()
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, list)
}

func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var req struct {
		Username      string `json:"username"`
		Email         string `json:"email"`
		Password      string `json:"password"`
		Role          string `json:"role"`
		QuotaMB       int64  `json:"quota_mb"`
		AllowOriginal bool   `json:"allow_original"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Password) < 6 {
		writeAppErr(w, http.StatusBadRequest, "请填写用户名、邮箱及至少 6 位密码")
		return
	}
	if req.Role != "admin" {
		req.Role = "user"
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	u, err := s.store.CreateUser(req.Username, req.Email, string(hash), req.Role, req.QuotaMB*1024*1024, req.AllowOriginal)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, "创建用户失败（用户名或邮箱已存在）")
		return
	}
	writeAppOK(w, u)
}

func (s *Server) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	adm := s.requireAdmin(w, r)
	if adm == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var req struct {
		Revision      *int64  `json:"revision,string"`
		Role          *string `json:"role"`
		Status        *string `json:"status"`
		QuotaMB       *int64  `json:"quota_mb"`
		AllowOriginal *bool   `json:"allow_original"`
		NewPassword   string  `json:"new_password"`
	}
	if err != nil || id <= 0 || json.NewDecoder(r.Body).Decode(&req) != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	const refresh = "账号资料已变更或修订号缺失，请刷新后重新编辑"
	if req.Revision == nil || *req.Revision < 0 {
		writeAppErr(w, http.StatusConflict, refresh)
		return
	}
	if (req.Role != nil && *req.Role != "admin" && *req.Role != "user") ||
		(req.Status != nil && *req.Status != "active" && *req.Status != "disabled") {
		writeAppErr(w, http.StatusBadRequest, "账号角色或状态无效")
		return
	}
	if id == adm.ID && ((req.Role != nil && *req.Role != "admin") || (req.Status != nil && *req.Status != "active")) {
		writeAppErr(w, http.StatusBadRequest, "不能降级或停用当前登录的管理员自身账号")
		return
	}
	changes := db.AdminUserChanges{Role: req.Role, Status: req.Status, AllowOriginal: req.AllowOriginal}
	if req.QuotaMB != nil {
		if *req.QuotaMB < 0 || *req.QuotaMB > math.MaxInt64>>20 {
			writeAppErr(w, http.StatusBadRequest, "账号配额超出范围")
			return
		}
		quota := *req.QuotaMB << 20
		changes.QuotaBytes = &quota
	}
	if pw := strings.TrimSpace(req.NewPassword); pw != "" {
		if len(pw) < 6 || len(pw) > 72 {
			writeAppErr(w, http.StatusBadRequest, "重置密码长度须为 6 至 72 字节")
			return
		}
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			writeAppErr(w, http.StatusInternalServerError, "无法更新密码")
			return
		}
		changes.PasswordHash = string(h)
	}
	if changes.Role == nil && changes.Status == nil && changes.QuotaBytes == nil && changes.AllowOriginal == nil && changes.PasswordHash == "" {
		writeAppErr(w, http.StatusBadRequest, "未提供要修改的字段")
		return
	}
	if err := s.store.UpdateAdminUser(r.Context(), adm.ID, id, *req.Revision, changes); err != nil {
		switch {
		case errors.Is(err, db.ErrAdminUserConflict):
			writeAppErr(w, http.StatusConflict, refresh)
		case errors.Is(err, db.ErrSettingsAdminRequired):
			writeAppErr(w, http.StatusForbidden, "管理员权限已变更")
		default:
			writeAppErr(w, http.StatusInternalServerError, "无法更新账号")
		}
		return
	}
	writeAppOK(w, map[string]any{})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	adm := s.requireAdmin(w, r)
	if adm == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if id == adm.ID {
		writeAppErr(w, http.StatusBadRequest, "不能删除当前登录的管理员自身")
		return
	}
	if err := s.store.DeleteUser(id); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

func (s *Server) handleAdminListInvites(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	list, err := s.store.ListInvites()
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, list)
}

func (s *Server) handleAdminCreateInvite(w http.ResponseWriter, r *http.Request) {
	adm := s.requireAdmin(w, r)
	if adm == nil {
		return
	}
	var req struct {
		QuotaMB    int64 `json:"quota_mb"`
		MaxUses    int   `json:"max_uses"`
		ExpireDays int   `json:"expire_days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	if req.QuotaMB <= 0 {
		req.QuotaMB = 2048
	}
	var exp int64
	if req.ExpireDays > 0 {
		exp = time.Now().Add(time.Duration(req.ExpireDays) * 24 * time.Hour).Unix()
	}
	ic, err := s.store.CreateInvite(req.QuotaMB*1024*1024, req.MaxUses, exp, adm.ID)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, ic)
}

func (s *Server) handleAdminDeleteInvite(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteInvite(id); err != nil {
		writeAppErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeAppOK(w, map[string]any{})
}

// Admin Database Info, Live MySQL Migration & Snapshot Backup
func (s *Server) handleAdminDBInfo(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	b := s.store.Boot()
	writeAppOK(w, map[string]any{
		"driver":      b.Driver,
		"sqlite_path": b.SQLitePath,
		"mysql_host":  b.MySQLHost,
		"mysql_port":  b.MySQLPort,
		"mysql_db":    b.MySQLDB,
		"mysql_user":  b.MySQLUser,
	})
}

func (s *Server) handleAdminMigrateMySQL(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var req struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Database string `json:"database"`
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAppErr(w, http.StatusBadRequest, "参数错误")
		return
	}
	counts, err := s.store.MigrateToMySQL(req.Host, req.Port, req.Database, req.User, req.Password)
	if err != nil {
		writeAppErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeAppOK(w, map[string]any{
		"migrated_tables": counts,
		"driver":          "mysql",
	})
}

func (s *Server) handleAdminBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.requireAdmin(w, r) == nil {
		return
	}
	dir, err := os.MkdirTemp("", "img-lite-backup-")
	const failure = "无法生成完整导出，请检查数据库和磁盘空间后重试"
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, failure)
		return
	}
	defer os.RemoveAll(dir)
	archivePath := filepath.Join(dir, "export.zip")
	archive, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, failure)
		return
	}
	zw := zip.NewWriter(archive)
	driver, writeErr := s.writeBackupArchive(r, zw, filepath.Join(dir, "img-lite.sqlite.db"))
	zipErr, fileErr := zw.Close(), archive.Close()
	if writeErr != nil || zipErr != nil || fileErr != nil {
		writeAppErr(w, http.StatusInternalServerError, failure)
		return
	}
	complete, err := os.Open(archivePath)
	if err != nil {
		writeAppErr(w, http.StatusInternalServerError, failure)
		return
	}
	defer complete.Close()
	kind := "metadata"
	if driver == "sqlite" {
		kind = "sqlite-export"
	}
	filename := fmt.Sprintf("img-lite-%s-%s.zip", kind, time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeContent(w, r, filename, time.Time{}, complete)
}

func (s *Server) writeBackupArchive(r *http.Request, zw *zip.Writer, snapshotPath string) (string, error) {
	entry, err := zw.Create("metadata_snapshot.json")
	if err != nil {
		return "", err
	}
	driver, err := s.store.ExportBackupMetadata(r.Context(), snapshotPath, entry)
	if err != nil {
		return "", err
	}
	add := func(name, path string, optional bool) error {
		file, err := os.Open(path)
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("invalid export file")
		}
		entry, err := zw.Create(name)
		if err != nil {
			return err
		}
		n, err := io.Copy(entry, file)
		if err != nil {
			return err
		}
		if n != info.Size() {
			return errors.New("export file size changed")
		}
		return nil
	}
	if driver == "sqlite" {
		if err := add("img-lite.sqlite.db", snapshotPath, false); err != nil {
			return "", err
		}
	}
	if err := add("watermark.png", filepath.Join(s.store.DataDir(), "watermark.png"), true); err != nil {
		return "", err
	}
	return driver, r.Context().Err()
}
