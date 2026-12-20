package server

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func (s *Server) tgWebAdmin(w http.ResponseWriter, r *http.Request) *model.User {
	w.Header().Set("Cache-Control", "private, no-store")
	u := s.cookieUser(r)
	if u == nil {
		writeAppErr(w, 401, "请先登录网页后台")
		return nil
	}
	if u.Role != "admin" {
		writeAppErr(w, 403, "需要管理员权限")
		return nil
	}
	return u
}

func decodeTGAdminJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeAppErr(w, 415, "仅接受网页后台 JSON 请求")
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || json.Unmarshal(body, dst) != nil {
		writeAppErr(w, 400, "参数错误")
		return false
	}
	return true
}

func (s *Server) handleTGAdminPolicy(w http.ResponseWriter, r *http.Request) {
	if s.tgWebAdmin(w, r) == nil {
		return
	}
	var req struct {
		Enabled      *bool   `json:"enabled"`
		WriteEnabled *bool   `json:"write_enabled"`
		Revision     *string `json:"revision"`
	}
	if !decodeTGAdminJSON(w, r, &req) {
		return
	}
	if (req.Enabled == nil) == (req.WriteEnabled == nil) || req.Revision == nil {
		writeAppErr(w, 400, "请指定一个开关及其配置版本")
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	actor := s.tgWebAdmin(w, r)
	if actor == nil {
		return
	}
	cfg, snapshot, err := s.store.ReadSettingsForUpdate(r.Context())
	if err != nil {
		writeAppErr(w, 503, "暂时无法读取配置")
		return
	}
	revision := cfg.TGAdminEpoch
	if req.WriteEnabled != nil {
		revision = cfg.TGAdminWriteEpoch
	}
	if *req.Revision != revision {
		writeAppErr(w, 409, "管理开关已变化，请刷新后重新核对")
		return
	}
	botReady := cfg.TGBotEnabled && strings.TrimSpace(cfg.TGBotToken) != ""
	if req.Enabled != nil && *req.Enabled && !botReady {
		writeAppErr(w, 400, "请先启用并保存 Telegram 机器人")
		return
	}
	if req.WriteEnabled != nil && *req.WriteEnabled && (!botReady || !cfg.TGAdminEnabled || cfg.TGAdminEpoch == "") {
		writeAppErr(w, 400, "请先开启 Telegram 管理入口")
		return
	}
	switch {
	case req.Enabled != nil && cfg.TGAdminEnabled != *req.Enabled:
		cfg.TGAdminEnabled = *req.Enabled
		cfg.TGAdminEpoch = rand.Text()
		cfg.TGAdminWriteEnabled = false
		cfg.TGAdminWriteEpoch = rand.Text()
	case req.WriteEnabled != nil && cfg.TGAdminWriteEnabled != *req.WriteEnabled:
		cfg.TGAdminWriteEnabled = *req.WriteEnabled
		cfg.TGAdminWriteEpoch = rand.Text()
	}
	if err := s.store.SaveSettingsAsAdmin(r.Context(), snapshot, cfg, actor.ID); err != nil {
		switch {
		case errors.Is(err, db.ErrSettingsChanged):
			writeAppErr(w, 409, "管理开关已变化，请刷新后重新核对")
		case errors.Is(err, db.ErrSettingsAdminRequired):
			writeAppErr(w, 403, "需要当前管理员权限")
		default:
			writeAppErr(w, 503, "暂时无法保存配置")
		}
		return
	}
	writeAppOK(w, map[string]any{
		"enabled": cfg.TGAdminEnabled, "revision": cfg.TGAdminEpoch,
		"write_enabled": cfg.TGAdminWriteEnabled, "write_revision": cfg.TGAdminWriteEpoch,
	})
}

func (s *Server) handleTGAdminConfirm(w http.ResponseWriter, r *http.Request) {
	u := s.tgWebAdmin(w, r)
	if u == nil {
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if !decodeTGAdminJSON(w, r, &req) {
		return
	}
	if len(req.Code) != 26 || !s.tgBot.ConfirmAdminBinding(r.Context(), u, req.Code) {
		writeAppErr(w, 400, "确认未完成：请在本人私聊重新生成口令")
		return
	}
	writeAppOK(w, map[string]any{"confirmed": true})
}

// General and network settings forms may be stale: they cannot write Telegram
// management policy. Replacing or turning off the bot revokes existing proofs.
func preserveTGAdminPolicy(current model.SystemSettings, next *model.SystemSettings) {
	next.TGAdminEnabled, next.TGAdminEpoch = current.TGAdminEnabled, current.TGAdminEpoch
	next.TGAdminWriteEnabled, next.TGAdminWriteEpoch = current.TGAdminWriteEnabled, current.TGAdminWriteEpoch
	if botConfigChanged(current, *next) {
		next.TGAdminEnabled = false
		next.TGAdminEpoch = rand.Text()
		next.TGAdminWriteEnabled = false
		next.TGAdminWriteEpoch = rand.Text()
	} else {
		next.TGBotToken = current.TGBotToken
	}
}

func botConfigChanged(current, next model.SystemSettings) bool {
	return current.TGBotEnabled != next.TGBotEnabled || strings.TrimSpace(current.TGBotToken) != strings.TrimSpace(next.TGBotToken)
}
