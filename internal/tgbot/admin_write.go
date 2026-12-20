package tgbot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"img-lite/internal/db"
)

const adminWritePrefix = "tgwrite:"

// Guarded by Manager.mu, with one preview per confirmed admin. The key
// reserves the slot before querying or sending, but no click is valid until
// Telegram returns the ID of the actual preview message.
type adminPendingWrite struct {
	key       string
	id        db.TGAdminIdentity
	preview   db.TGAdminPreview
	messageID int64
}

// A receipt cannot be submitted to ApplyTGAdminWrite. Retain at most one
// per chat, and never retain a username or the executable preview here.
type expiredAdminWrite struct {
	key                 string
	id                  db.TGAdminIdentity
	messageID, targetID int64
	action              db.TGAdminAction
	oldValue, newValue  string
	until               time.Time
}

// Caller holds m.mu. Only a delivered preview can leave a receipt.
func (m *Manager) expireAdminWrites(now time.Time) {
	for chat, receipt := range m.admin.expired {
		if !now.Before(receipt.until) {
			delete(m.admin.expired, chat)
		}
	}
	for chat, p := range m.admin.writes {
		if p.messageID <= 0 || now.Before(p.preview.ExpiresAt()) {
			continue
		}
		delete(m.admin.writes, chat)
		until := p.preview.ExpiresAt().Add(10 * time.Minute)
		if !now.Before(until) {
			continue
		}
		if m.admin.expired == nil {
			m.admin.expired = make(map[int64]expiredAdminWrite)
		}
		m.admin.expired[chat] = expiredAdminWrite{
			id: p.id, key: p.key, messageID: p.messageID, until: until,
			targetID: p.preview.Target().ID, action: p.preview.Action(), oldValue: p.preview.OldValue(), newValue: p.preview.NewValue(),
		}
	}
}

func (m *Manager) previewAdminWrite(ctx context.Context, token string, id db.TGAdminIdentity, args []string, reply func(string, any) int64) {
	const usage = "查询用户 ID 后，可使用 <code>/adminwrite disable ID</code>、<code>/adminwrite restore ID</code> 或 <code>/adminwrite quota ID MiB</code>。写操作须在网页后台单独开启。"
	if len(args) < 2 || len(args) > 3 {
		reply(usage, nil)
		return
	}
	action := db.TGAdminAction(args[0])
	target, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || target <= 0 || (action != db.TGAdminDisable && action != db.TGAdminRestore && action != db.TGAdminQuota) || (action == db.TGAdminQuota) != (len(args) == 3) {
		reply(usage, nil)
		return
	}
	var quota int64
	if action == db.TGAdminQuota {
		quota, err = strconv.ParseInt(args[2], 10, 64)
		if err != nil || quota <= 0 || quota > 1048576 {
			reply("配额须为 1–1048576 MiB 的整数，不得低于已用容量。", nil)
			return
		}
	}
	key := rand.Text()
	m.mu.Lock()
	if m.activeToken != token || m.admin.grants[id.UserID].id != id {
		m.mu.Unlock()
		reply(adminDenied, nil)
		return
	}
	if m.admin.writes == nil {
		m.admin.writes = make(map[int64]adminPendingWrite)
	}
	m.expireAdminWrites(time.Now())
	m.admin.writes[id.ChatID] = adminPendingWrite{key: key, id: id}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if p := m.admin.writes[id.ChatID]; p.key == key && p.messageID <= 0 {
			delete(m.admin.writes, id.ChatID)
		}
	}()

	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	p, err := m.store.PreviewTGAdminWrite(query, token, id, target, action, quota)
	var live db.TGAdminIdentity
	var ok bool
	if err == nil {
		live, ok = m.adminIdentity(query, token, id.ChatID)
	}
	cancel()
	m.mu.Lock()
	current := m.activeToken == token && m.admin.grants[id.UserID].id == id && m.admin.writes[id.ChatID].key == key
	m.mu.Unlock()
	if err != nil || !ok || live != id || !current {
		reply("无法生成预览。请核对写开关、目标账号和当前值。", nil)
		return
	}

	u := p.Target()
	var from, to, impact string
	switch action {
	case db.TGAdminDisable:
		from, to = "正常", "已停用"
		impact = "停用后不能继续访问账号或上传；历史公开链接不因此撤回。"
	case db.TGAdminRestore:
		from, to = "已停用", "正常"
		impact = "恢复后，用户可按原有权限访问账号及上传。"
	case db.TGAdminQuota:
		from = "不限"
		if u.QuotaBytes > 0 {
			from = fmt.Sprintf("%d 字节", u.QuotaBytes)
		}
		to = fmt.Sprintf("%d MiB", quota)
		impact = "改变后续上传容量，不删除已有图片。"
	}
	text := fmt.Sprintf("<b>账号变更预览</b>\n目标：%s（ID：%d）\n原值：%s\n新值：%s\n影响：%s\n请在 60 秒内确认；重复点击不再生效。", adminUsernameHTML(u.Username), u.ID, from, to, impact)
	mid := reply(text, map[string]any{"inline_keyboard": [][]map[string]string{{
		{"text": "确认变更", "callback_data": adminWritePrefix + key + ":yes"},
		{"text": "取消", "callback_data": adminWritePrefix + key + ":no"},
	}}})
	if mid <= 0 {
		reply("确认消息发送失败，请重试。", nil)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeToken == token && m.admin.grants[id.UserID].id == id && m.admin.writes[id.ChatID].key == key && time.Now().Before(p.ExpiresAt()) {
		m.admin.writes[id.ChatID] = adminPendingWrite{key: key, id: id, preview: p, messageID: mid}
	}
}

func (m *Manager) handleAdminWriteCallback(ctx context.Context, token string, cb *tgCallbackQuery, answer func(string)) bool {
	rest, ok := strings.CutPrefix(cb.Data, adminWritePrefix)
	if !ok {
		return false
	}
	key, choice, ok := strings.Cut(rest, ":")
	if !ok || len(key) != 26 || (choice != "yes" && choice != "no") || cb.From.IsBot || cb.Message == nil || cb.Message.Date <= 0 || !privateAdminChat(cb.Message.Chat, cb.From.ID) {
		answer(adminDenied)
		return true
	}
	// Match and consume the local proof even if live authorization cannot be
	// read. This step is not authorization and never calls the write routine.
	chat := cb.Message.Chat.ID
	m.mu.Lock()
	m.expireAdminWrites(time.Now())
	if r, ok := m.admin.expired[chat]; ok && m.activeToken == token && r.id.ChatID == chat && m.admin.grants[r.id.UserID].id == r.id && r.key == key && r.messageID == cb.Message.MessageID {
		delete(m.admin.expired, chat)
		m.mu.Unlock()
		if choice == "yes" {
			slog.Warn("telegram admin write not confirmed", "actor_id", r.id.UserID, "target_id", r.targetID,
				"action", string(r.action), "old_value", r.oldValue, "new_value", r.newValue, "result", "expired")
		}
		answer(adminDenied)
		return true
	}
	p := m.admin.writes[chat]
	matches := m.activeToken == token && p.id.ChatID == chat && m.admin.grants[p.id.UserID].id == p.id && p.key == key && p.messageID > 0 && p.messageID == cb.Message.MessageID
	if matches {
		delete(m.admin.writes, chat)
	}
	m.mu.Unlock()
	if !matches {
		answer(adminDenied)
		return true
	}
	if !time.Now().Before(p.preview.ExpiresAt()) {
		if choice == "yes" {
			logAdminWriteFailure(p.id, p.preview, "expired")
		}
		answer(adminDenied)
		return true
	}
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	id, authErr := m.readAdminIdentity(query, token, chat)
	if authErr != nil || id != p.id || !m.hasAdminGrant(id) {
		if choice == "yes" {
			outcome := "authorization_revoked"
			if authErr != nil && !errors.Is(authErr, sql.ErrNoRows) {
				outcome = "authorization_unavailable"
			}
			logAdminWriteFailure(p.id, p.preview, outcome)
		}
		answer(adminDenied)
		return true
	}
	if choice == "no" {
		answer("已取消，未更改账号。")
		return true
	}

	// Consumed before touching the database. The transaction still rechecks
	// authorization, policy, expiry, and target under its own locks.
	err := m.store.ApplyTGAdminWrite(query, token, id, p.preview)
	result := "账号变更已生效并记入审计。"
	if err != nil {
		outcome := "unconfirmed"
		if errors.Is(err, db.ErrTGAdminStale) {
			outcome = "stale"
		}
		logAdminWriteFailure(id, p.preview, outcome)
		result = "未能确认变更结果。请重新查询账号状态，再决定是否发起新预览。"
	}
	answer("")
	m.sendAdminHTML(ctx, token, id.ChatID, 0, result, nil)
	return true
}

// The success record is committed with the account change. A failed or
// uncertain commit goes to the service log instead: the DB may be unavailable.
// The preview values are bounded quota bytes or known account states.
func logAdminWriteFailure(id db.TGAdminIdentity, p db.TGAdminPreview, result string) {
	slog.Warn("telegram admin write not confirmed", "actor_id", id.UserID, "target_id", p.Target().ID,
		"action", string(p.Action()), "old_value", p.OldValue(), "new_value", p.NewValue(), "result", result)
}
