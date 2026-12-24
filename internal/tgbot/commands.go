package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"img-lite/internal/db"
)

type botCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}
type menuLevel int

const (
	menuClear menuLevel = iota
	menuPublic
	menuRead
	menuWrite
)

func commands(level menuLevel) []botCommand {
	list := []botCommand{{"start", "开始使用"}, {"help", "使用帮助"}, {"bind", "绑定图床账号"}, {"me", "账号信息与存储配额"}, {"mode", "切换原图与压缩模式"}, {"albums", "选择默认相册"}, {"fetch", "通过链接转存网络图片"}}
	if level >= menuRead {
		list = append(list, botCommand{"admin", "管理面板"}, botCommand{"stats", "站点概况"}, botCommand{"today", "今日数据"}, botCommand{"status", "上传状态"}, botCommand{"user", "查询用户（附编号或用户名）"})
	}
	if level == menuWrite {
		list = append(list, botCommand{"adminwrite", "用户管理操作（需确认）"})
	}
	return list
}

type menuResponse struct {
	OK         bool
	Result     bool
	ErrorCode  int `json:"error_code"`
	Parameters struct {
		Retry int64 `json:"retry_after"`
	}
}
type menuWait time.Duration

func (menuWait) Error() string { return "Telegram 快捷菜单限流" }
func (v menuResponse) rateLimit() menuWait {
	if v.Parameters.Retry > math.MaxInt64/int64(time.Second) {
		return menuWait(math.MaxInt64)
	}
	return menuWait(time.Duration(max(60, v.Parameters.Retry)) * time.Second)
}
func (m *Manager) publishMenu(ctx context.Context, token string, chat int64, level menuLevel) error {
	scope := map[string]any{"type": "all_private_chats"}
	if chat > 0 {
		scope = map[string]any{"type": "chat", "chat_id": chat}
	}
	payload := map[string]any{"scope": scope}
	method := "deleteMyCommands"
	if level != menuClear {
		method = "setMyCommands"
		payload["commands"] = commands(level)
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := m.tgCall(call, token, method, payload)
	if err != nil {
		return err
	}
	var v menuResponse
	if json.Unmarshal(raw, &v) == nil && v.OK && v.Result {
		return nil
	}
	if v.ErrorCode == 429 {
		return v.rateLimit()
	}
	return errors.New("Telegram 快捷菜单请求未确认")
}

// A failed bot check forbids even cleanup with this token.
func (m *Manager) adminMenuPolicy(ctx context.Context, token string, id db.TGAdminIdentity) (menuLevel, bool) {
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cfg, err := m.store.ReadSettingsContext(query)
	m.mu.Lock()
	active := m.activeToken == token && token != ""
	m.mu.Unlock()
	if err != nil || !active || !cfg.TGBotEnabled || strings.TrimSpace(cfg.TGBotToken) != token {
		return menuClear, false
	}
	if !cfg.TGAdminEnabled || cfg.TGAdminEpoch != id.Epoch || !m.hasAdminGrant(id) {
		return menuClear, true
	}
	if cfg.TGAdminWriteEnabled && cfg.TGAdminWriteEpoch != "" {
		return menuWrite, true
	}
	return menuRead, true
}

// Only record scopes we may have overwritten, never tokens or grants. The
// empty marker precedes setMyCommands so a timeout or restart is recoverable.
func (m *Manager) syncMenus(ctx context.Context, token string, botID int64, applied map[int64]menuLevel) time.Duration {
	m.menuMu.Lock()
	defer m.menuMu.Unlock()
	const tick = 30 * time.Second
	if ctx.Err() != nil || botID <= 0 || !m.currentBot(ctx, token) {
		return tick
	}
	dir := filepath.Join(m.store.DataDir(), ".tg-menus-"+strconv.FormatInt(botID, 10))
	chats := map[int64]bool{0: true}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		log.Print("无法读取 Telegram 快捷菜单记录")
	}
	for _, e := range entries {
		n, err := strconv.ParseInt(e.Name(), 10, 64)
		if err == nil && n > 0 && strconv.FormatInt(n, 10) == e.Name() && e.Type().IsRegular() {
			chats[n] = true
		}
	}
	m.mu.Lock()
	for _, g := range m.admin.grants {
		if g.id.ChatID > 0 {
			chats[g.id.ChatID] = true
		}
	}
	m.mu.Unlock()
	for n := range applied {
		chats[n] = true
	}
	for chat := range chats {
		if ctx.Err() != nil {
			return tick
		}
		level := menuPublic
		var id db.TGAdminIdentity
		path := filepath.Join(dir, strconv.FormatInt(chat, 10))
		if chat != 0 {
			level = menuClear
			var ok bool
			if id, ok = m.adminIdentity(ctx, token, chat); ok && m.hasAdminGrant(id) {
				if level, ok = m.adminMenuPolicy(ctx, token, id); !ok {
					return tick
				}
			}
		}
		if prev, ok := applied[chat]; ok && prev == level {
			continue
		}
		if level == menuClear {
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				delete(applied, chat)
				continue
			}
		}
		if level >= menuRead {
			if os.MkdirAll(dir, 0700) != nil {
				log.Print("无法建立 Telegram 快捷菜单目录")
				continue
			}
			file, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e == nil {
				if file.Close() != nil {
					continue
				}
			} else if info, e := os.Lstat(path); e != nil || !info.Mode().IsRegular() {
				continue
			}
			latest, ok := m.adminMenuPolicy(ctx, token, id)
			if !ok {
				return tick
			}
			level = min(level, latest)
		} else if !m.currentBot(ctx, token) {
			return tick
		}
		delete(applied, chat) // unknown result must not suppress the next correction
		err := m.publishMenu(ctx, token, chat, level)
		if err != nil {
			if ctx.Err() != nil {
				return tick
			}
			log.Print("Telegram 快捷菜单同步未确认，将稍后重试")
			var wait menuWait
			if errors.As(err, &wait) {
				return time.Duration(wait)
			}
			continue
		}
		if level == menuClear {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				log.Print("无法清理 Telegram 快捷菜单记录")
			}
		} else {
			applied[chat] = level
		}
	}
	return tick
}
func (m *Manager) menuLoop(ctx context.Context, token string, botID int64) {
	applied := make(map[int64]menuLevel)
	for ctx.Err() == nil {
		delay := m.syncMenus(ctx, token, botID, applied)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
