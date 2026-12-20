package tgbot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

const adminDenied = "当前操作不可用。"

type adminChallenge struct {
	code  string
	id    db.TGAdminIdentity
	until time.Time
}

type adminGrant struct {
	id        db.TGAdminIdentity
	panel     string
	messageID int64
	until     time.Time
}

// Enrollment, panels and pending writes are process-local. A restart requires fresh web
// confirmation and cannot revive Telegram buttons from a previous process.
type adminState struct {
	pending map[int64]adminChallenge
	grants  map[int64]adminGrant
	writes  map[int64]adminPendingWrite
	expired map[int64]expiredAdminWrite
}

func privateAdminChat(chat tgChat, from int64) bool {
	return chat.Type == "private" && from > 0 && chat.ID == from
}

func directAdminMessage(msg *tgMessage) bool {
	return ownPrivateChat(msg.Chat, msg.From) && len(msg.ForwardOrigin) == 0 && msg.ForwardDate == 0 && msg.ViaBot == nil
}

func (m *Manager) adminIdentity(ctx context.Context, token string, chat int64) (db.TGAdminIdentity, bool) {
	id, err := m.readAdminIdentity(ctx, token, chat)
	return id, err == nil
}

func (m *Manager) readAdminIdentity(ctx context.Context, token string, chat int64) (db.TGAdminIdentity, error) {
	m.mu.Lock()
	current := m.activeToken
	m.mu.Unlock()
	if current == "" || current != token {
		return db.TGAdminIdentity{}, sql.ErrNoRows
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return m.store.ReadTGAdminIdentity(checkCtx, token, chat)
}

func (m *Manager) hasAdminGrant(id db.TGAdminIdentity) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	grant, ok := m.admin.grants[id.UserID]
	return ok && grant.id == id
}

func (m *Manager) adminMessageAllowed(ctx context.Context, token string, msg *tgMessage) bool {
	if !directAdminMessage(msg) {
		return false
	}
	id, ok := m.adminIdentity(ctx, token, msg.Chat.ID)
	return ok && m.hasAdminGrant(id)
}

// ConfirmAdminBinding is called only for the current cookie-authenticated web
// admin. The private chat must still match the challenge exactly.
func (m *Manager) ConfirmAdminBinding(ctx context.Context, u *model.User, code string) bool {
	m.mu.Lock()
	challenge, exists := m.admin.pending[u.ID]
	token := m.activeToken
	if !exists || code != challenge.code || !time.Now().Before(challenge.until) {
		m.mu.Unlock()
		return false
	}
	delete(m.admin.pending, u.ID)
	m.mu.Unlock()
	id, ok := m.adminIdentity(ctx, token, u.TGChatID)
	if !ok || id != challenge.id || id.UserID != u.ID {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeToken != token {
		return false
	}
	if m.admin.grants == nil {
		m.admin.grants = make(map[int64]adminGrant)
	}
	// The old chat may already belong to another confirmed administrator.
	// Clear it only if the records still belong to the displaced grant.
	if prior, ok := m.admin.grants[id.UserID]; ok {
		old := prior.id
		if m.admin.writes[old.ChatID].id == old {
			delete(m.admin.writes, old.ChatID)
		}
		if m.admin.expired[old.ChatID].id == old {
			delete(m.admin.expired, old.ChatID)
		}
	}
	// The newly confirmed chat starts a fresh enrollment, not a continuation
	// of any previous owner's confirmation or receipt.
	delete(m.admin.writes, id.ChatID)
	delete(m.admin.expired, id.ChatID)
	m.admin.grants[id.UserID] = adminGrant{id: id}
	return true
}

func (m *Manager) handleAdminMessage(ctx context.Context, token string, msg *tgMessage, text string) bool {
	args := strings.Fields(text)
	if len(args) == 0 {
		return false
	}
	command, suffix, addressed := strings.Cut(args[0], "@")
	switch command {
	case "/adminbind", "/admin", "/stats", "/today", "/status", "/user", "/adminwrite":
	default:
		return false
	}
	if addressed {
		_, name, _ := m.Status()
		if name == "" || !strings.EqualFold(suffix, name) {
			return true
		}
	}
	if !directAdminMessage(msg) {
		return true
	}
	id, ok := m.adminIdentity(ctx, token, msg.Chat.ID)
	reply := func(text string, keyboard any) int64 {
		return m.sendAdminHTML(ctx, token, msg.Chat.ID, msg.MessageID, text, keyboard)
	}
	if !ok || (command != "/user" && command != "/adminwrite" && len(args) != 1) {
		reply(adminDenied, nil)
		return true
	}
	if command == "/adminbind" {
		code := rand.Text()
		m.mu.Lock()
		if m.admin.pending == nil {
			m.admin.pending = make(map[int64]adminChallenge)
		}
		now := time.Now()
		for uid, entry := range m.admin.pending {
			if !now.Before(entry.until) {
				delete(m.admin.pending, uid)
			}
		}
		m.admin.pending[id.UserID] = adminChallenge{code: code, id: id, until: now.Add(5 * time.Minute)}
		m.mu.Unlock()
		reply("请在已登录的图床网页端确认本人绑定。口令五分钟内有效，请勿转发：\n<code>"+code+"</code>", nil)
		return true
	}
	if command != "/admin" {
		if !m.hasAdminGrant(id) {
			reply(adminDenied, nil)
		} else if command == "/adminwrite" {
			m.previewAdminWrite(ctx, token, id, args[1:], reply)
		} else if command == "/user" {
			// Preserve internal whitespace for exact username matching.
			query := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), args[0]))
			reply(m.adminRead(ctx, token, id, "user", []string{query}), nil)
		} else {
			reply(m.adminRead(ctx, token, id, command[1:], args[1:]), nil)
		}
		return true
	}
	m.mu.Lock()
	grant, ok := m.admin.grants[id.UserID]
	if ok && grant.id == id {
		grant.panel = rand.Text()
		grant.messageID = 0
		grant.until = time.Now().Add(10 * time.Minute)
		m.admin.grants[id.UserID] = grant
	}
	m.mu.Unlock()
	if !ok || grant.id != id {
		reply(adminDenied, nil)
	} else {
		mid := reply("<b>站点管理</b> · 查询面板\n写操作默认关闭，须在网页后台单独开启。", map[string]any{"inline_keyboard": [][]map[string]string{
			{{"text": "全站概况", "callback_data": "tgadmin:" + grant.panel + ":stats"}, {"text": "今日变化", "callback_data": "tgadmin:" + grant.panel + ":today"}},
			{{"text": "上传状态", "callback_data": "tgadmin:" + grant.panel + ":status"}, {"text": "用户查询", "callback_data": "tgadmin:" + grant.panel + ":user"}},
		}})
		m.mu.Lock()
		if current := m.admin.grants[id.UserID]; current == grant {
			grant.messageID = mid
			m.admin.grants[id.UserID] = grant
		}
		m.mu.Unlock()
	}
	return true
}

func (m *Manager) sendAdminHTML(ctx context.Context, token string, chatID, replyTo int64, text string, keyboard any) int64 {
	raw, err := m.sendHTMLMessage(ctx, token, chatID, replyTo, text, keyboard, true)
	var response struct {
		OK     bool `json:"ok"`
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if err != nil || json.Unmarshal(raw, &response) != nil || !response.OK {
		return 0
	}
	return response.Result.MessageID
}

func (m *Manager) adminRead(ctx context.Context, token string, id db.TGAdminIdentity, action string, args []string) string {
	// Bound query time independently of Telegram polling and never send raw DB errors.
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	text := m.readAdminData(queryCtx, id, action, args)
	live, ok := m.adminIdentity(queryCtx, token, id.ChatID)
	if !ok || live != id || !m.hasAdminGrant(live) {
		return adminDenied
	}
	return text
}

type AdminUploadStatus struct {
	Mode                         string
	Waiting, Active              int
	RejectedLimits, RejectedBusy uint64
}

// Reserve space for the account ID, fields and controls in both 4096-unit replies.
func adminUsernameHTML(name string) string {
	if end := telegramTextPrefix(name, 3800); end < len(name) {
		name = name[:end] + "…"
	}
	return html.EscapeString(name)
}

// telegramTextPrefix returns the UTF-8 byte boundary within a UTF-16 budget.
func telegramTextPrefix(text string, units int) int {
	for i, r := range text {
		units -= utf16.RuneLen(r)
		if units < 0 {
			return i
		}
	}
	return len(text)
}

func (m *Manager) readAdminData(ctx context.Context, id db.TGAdminIdentity, action string, args []string) string {
	const unavailable = "查询暂不可用。"
	switch action {
	case "stats":
		stats, err := id.ReadOverview(ctx)
		if err != nil {
			return unavailable
		}
		return fmt.Sprintf("<b>全站概况</b>\n账号：%d\n现存图片：%d\n图片记录容量：%s\n本地：%s\n外部：%s\n未知：%s\n按当前存储策略分类，不含缩略图，不代表实际磁盘用量。", stats.Users, stats.Images, humanBytes(stats.Total), humanBytes(stats.Local), humanBytes(stats.External), humanBytes(stats.Unknown))
	case "today":
		start := time.Now().UTC().Truncate(24 * time.Hour)
		users, images, err := id.ReadDaily(ctx, start.Unix(), start.Add(24*time.Hour).Unix())
		if err != nil {
			return unavailable
		}
		return fmt.Sprintf("<b>今日变化</b> · %s UTC\n新增账号：%d\n现存今日上传：%d\n按数据库现存记录统计，不含已删除记录。", start.Format(time.DateOnly), users, images)
	case "status":
		const unknown = "<b>上传状态</b>\n当前档位、队列与拒绝统计：未知。"
		if m.uploadStatus == nil {
			return unknown
		}
		s, err := m.uploadStatus(ctx)
		if err != nil {
			return unknown
		}
		mode := "未知"
		switch s.Mode {
		case "eco":
			mode = "节能"
		case "balanced":
			mode = "均衡"
		case "custom":
			mode = "自定义"
		}
		return fmt.Sprintf("<b>上传状态</b>\n当前档位：%s\n处理中：%d · 排队：%d\n最近约一小时的资源拒绝：上限 %d，繁忙或超时 %d。仅统计本进程进入应用上传处理后的资源拒绝，不含 Telegram 接收或下载失败；重启清零。", mode, s.Active, s.Waiting, s.RejectedLimits, s.RejectedBusy)
	case "user":
		const prompt = "请输入数字 ID 或精准用户名，例如 <code>/user id 123</code> 或 <code>/user name Exact.Name</code>。"
		if len(args) != 1 {
			return prompt
		}
		query := args[0]
		if telegramTextPrefix(query, 4096-len("/user ")) != len(query) {
			return prompt
		}
		fields := strings.Fields(query)
		if len(fields) == 0 {
			return prompt
		}
		kind, username := "", query
		if len(fields) > 1 && (fields[0] == "id" || fields[0] == "name") {
			kind = fields[0]
			username = strings.TrimSpace(strings.TrimPrefix(query, kind))
		} else if len(fields) != 1 || strings.Contains(query, "@") {
			return prompt
		}
		if kind != "name" && len(username) > 256 {
			return prompt
		}
		var userID int64
		digits := strings.Trim(username, "0123456789") == ""
		if kind == "id" || (kind == "" && digits) {
			if !digits {
				return prompt
			}
			var err error
			userID, err = strconv.ParseInt(username, 10, 64)
			if err != nil || userID <= 0 {
				return prompt
			}
		}
		u, err := id.ReadUserSummary(ctx, userID, username)
		if errors.Is(err, sql.ErrNoRows) {
			return "未找到该用户。"
		}
		if err != nil {
			return unavailable
		}
		status := "未知"
		switch u.Status {
		case "active":
			status = "正常"
		case "disabled":
			status = "已停用"
		}
		quota := "不限"
		if u.QuotaBytes > 0 {
			quota = humanBytes(u.QuotaBytes)
		}
		return fmt.Sprintf("<b>用户查询</b>\nID：%d\n用户名：%s\n状态：%s\n已用容量：%s\n配额：%s", u.ID, adminUsernameHTML(u.Username), status, humanBytes(u.UsedBytes), quota)
	}
	return adminDenied
}

func (m *Manager) handleAdminCallback(ctx context.Context, token string, cb *tgCallbackQuery, answer func(string)) bool {
	rest, ok := strings.CutPrefix(cb.Data, "tgadmin:")
	if !ok {
		return false
	}
	panel, action, ok := strings.Cut(rest, ":")
	if !ok || panel == "" || (action != "stats" && action != "today" && action != "status" && action != "user") || cb.From.IsBot || cb.Message == nil || cb.Message.Date <= 0 || !privateAdminChat(cb.Message.Chat, cb.From.ID) {
		answer(adminDenied)
		return true
	}
	id, ok := m.adminIdentity(ctx, token, cb.Message.Chat.ID)
	if !ok {
		answer(adminDenied)
		return true
	}
	m.mu.Lock()
	grant := m.admin.grants[id.UserID]
	m.mu.Unlock()
	if grant.id != id || grant.panel != panel || grant.messageID <= 0 || grant.messageID != cb.Message.MessageID || !time.Now().Before(grant.until) {
		answer(adminDenied)
		return true
	}
	answer("")
	m.sendAdminHTML(ctx, token, id.ChatID, 0, m.adminRead(ctx, token, id, action, nil), nil)
	return true
}
