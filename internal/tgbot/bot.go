package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
)

type UploadHandler func(ctx context.Context, account db.TGAccount, u *model.User, filename string, raw []byte, albumID int64, wantOriginal bool) (*model.Image, error)
type DeleteHandler func(ctx context.Context, account db.TGAccount, key string) error
type ToggleVisHandler func(ctx context.Context, account db.TGAccount, key string) (string, error)
type CanOriginalChecker func(u *model.User) bool

// ErrUploadBusy lets the upload handler report capacity issues without exposing
// its own errors, which may contain storage service responses or internal paths.
var ErrUploadBusy = errors.New("upload temporarily unavailable")

type bindEntry struct {
	userID    int64
	proof     db.TGBindProof
	expiresAt int64
}

type Manager struct {
	store        *db.Store
	onUpload     UploadHandler
	onURLFetch   URLFetchHandler
	canURLFetch  CanURLFetchChecker
	onDelete     DeleteHandler
	onToggle     ToggleVisHandler
	canOriginal  CanOriginalChecker
	uploadStatus func(context.Context) (AdminUploadStatus, error)
	httpCli      *http.Client
	pollCli      *http.Client

	menuMu      sync.Mutex
	mu          sync.Mutex
	activeToken string
	cancelFn    context.CancelFunc
	botUsername string
	running     bool
	lastErr     string
	bindCodes   map[string]bindEntry
	admin       adminState
}

func NewManager(store *db.Store, onUpload UploadHandler, onDelete DeleteHandler, onToggle ToggleVisHandler, canOriginal CanOriginalChecker, uploadStatus func(context.Context) (AdminUploadStatus, error)) *Manager {
	return &Manager{
		store:        store,
		onUpload:     onUpload,
		onDelete:     onDelete,
		onToggle:     onToggle,
		canOriginal:  canOriginal,
		uploadStatus: uploadStatus,
		httpCli:      &http.Client{Timeout: 30 * time.Second},
		pollCli:      &http.Client{Timeout: 35 * time.Second},
		bindCodes:    make(map[string]bindEntry),
	}
}

func (m *Manager) Status() (running bool, botUsername string, lastErr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running, m.botUsername, m.lastErr
}

func (m *Manager) CreateBindCode(ctx context.Context, userID int64) string {
	m.mu.Lock()
	token := m.activeToken
	m.mu.Unlock()
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	proof, err := m.store.ReadTGBindProof(query, token, userID)
	if err != nil {
		return ""
	}
	code := "BD-" + strings.ToUpper(db.RandomSlug(8))
	now := time.Now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.bindCodes {
		if now > v.expiresAt {
			delete(m.bindCodes, k)
		}
	}
	m.bindCodes[code] = bindEntry{
		userID:    userID,
		proof:     proof,
		expiresAt: now + 300, // 5 minutes
	}
	return code
}

func (m *Manager) consumeBindCode(code string) (bindEntry, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.bindCodes[code]
	delete(m.bindCodes, code)
	if !ok || time.Now().Unix() > e.expiresAt {
		return bindEntry{}, false
	}
	return e, true
}

func (m *Manager) SyncConfig(enabled bool, token string) {
	token = strings.TrimSpace(token)
	m.mu.Lock()
	defer m.mu.Unlock()

	if !enabled || token == "" {
		if m.cancelFn != nil {
			m.cancelFn()
			m.cancelFn = nil
		}
		m.activeToken = ""
		m.admin = adminState{}
		m.running = false
		m.botUsername = ""
		m.lastErr = ""
		return
	}

	if m.running && m.activeToken == token && m.cancelFn != nil {
		return
	}

	if m.cancelFn != nil {
		m.cancelFn()
	}
	ctx, cancel := context.WithCancel(context.Background())
	if m.activeToken != token {
		m.admin = adminState{}
	}
	m.activeToken = token
	m.cancelFn = cancel
	m.running = true
	m.lastErr = ""

	go m.pollLoop(ctx, token)
}

// Telegram Bot JSON types
type tgUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	IsBot    bool   `json:"is_bot"`
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgPhotoSize struct {
	FileID   string `json:"file_id"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	FileSize int64  `json:"file_size"`
}

type tgDocument struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	FileSize int64  `json:"file_size"`
}

type tgMessage struct {
	MessageID     int64           `json:"message_id"`
	Date          int64           `json:"date"`
	From          *tgUser         `json:"from"`
	Chat          tgChat          `json:"chat"`
	Text          string          `json:"text"`
	Caption       string          `json:"caption"`
	Photo         []tgPhotoSize   `json:"photo"`
	Document      *tgDocument     `json:"document"`
	Animation     *tgDocument     `json:"animation"`
	ForwardOrigin json.RawMessage `json:"forward_origin"`
	ForwardDate   int64           `json:"forward_date"`
	ViaBot        *tgUser         `json:"via_bot"`
}

type tgCallbackQuery struct {
	ID      string     `json:"id"`
	From    tgUser     `json:"from"`
	Message *tgMessage `json:"message"`
	Data    string     `json:"data"`
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

func (m *Manager) tgCall(ctx context.Context, token, method string, payload any) ([]byte, error) {
	url := fmt.Sprintf("https://api.telegram.org/bot%s/%s", token, method)
	var body io.Reader
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, fmt.Errorf("无法构建 Telegram API 请求")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cli := m.httpCli
	if method == "getUpdates" {
		cli = m.pollCli
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Telegram API 失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests && (method == "setMyCommands" || method == "deleteMyCommands") {
		var v menuResponse
		_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&v)
		return nil, v.rateLimit()
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("Bot Token 无效")
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Telegram API 请求失败 (HTTP %d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Telegram API 响应失败")
	}
	return raw, nil
}

func (m *Manager) pollLoop(ctx context.Context, token string) {
	// Verify bot identity via getMe
	rawMe, err := m.tgCall(ctx, token, "getMe", nil)
	if err != nil {
		m.mu.Lock()
		m.lastErr = err.Error()
		m.running = false
		m.mu.Unlock()
		return
	}
	var meRes struct {
		OK     bool `json:"ok"`
		Result struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawMe, &meRes); err != nil || !meRes.OK {
		m.mu.Lock()
		m.lastErr = "Bot Token 无效或 Telegram 校验失败"
		m.running = false
		m.mu.Unlock()
		return
	}

	// Ensure webhook is cleared so getUpdates works cleanly
	_, _ = m.tgCall(ctx, token, "deleteWebhook", map[string]any{"drop_pending_updates": false})

	m.mu.Lock()
	m.botUsername = meRes.Result.Username
	m.lastErr = ""
	m.mu.Unlock()
	log.Printf("Telegram 机器人已上线: @%s", meRes.Result.Username)

	if meRes.Result.ID > 0 {
		go m.menuLoop(ctx, token, meRes.Result.ID)
	}
	var offset int64
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		raw, err := m.tgCall(ctx, token, "getUpdates", map[string]any{
			"offset":          offset,
			"timeout":         25,
			"allowed_updates": []string{"message", "callback_query"},
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(3 * time.Second)
			continue
		}

		var res struct {
			OK     bool       `json:"ok"`
			Result []tgUpdate `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || !res.OK {
			time.Sleep(3 * time.Second)
			continue
		}

		for _, upd := range res.Result {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			if upd.Message != nil {
				m.handleMessage(ctx, token, upd.Message)
			} else if upd.CallbackQuery != nil {
				m.handleCallback(ctx, token, upd.CallbackQuery)
			}
		}
	}
}

func (m *Manager) sendHTML(ctx context.Context, token string, chatID, replyTo int64, text string, keyboard any) {
	_, _ = m.sendHTMLMessage(ctx, token, chatID, replyTo, text, keyboard, false)
}

func (m *Manager) sendHTMLMessage(ctx context.Context, token string, chatID, replyTo int64, text string, keyboard any, protect bool) ([]byte, error) {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if protect {
		payload["protect_content"] = true
	}
	if replyTo > 0 {
		payload["reply_to_message_id"] = replyTo
	}
	if keyboard != nil {
		payload["reply_markup"] = keyboard
	}
	return m.tgCall(ctx, token, "sendMessage", payload)
}

func humanBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	if b < 1048576 {
		return fmt.Sprintf("%.1f KB", float64(b)/1024.0)
	}
	if b < 1073741824 {
		return fmt.Sprintf("%.2f MB", float64(b)/1048576.0)
	}
	return fmt.Sprintf("%.2f GB", float64(b)/1073741824.0)
}

func ownPrivateChat(chat tgChat, from *tgUser) bool {
	return from != nil && !from.IsBot && privateAdminChat(chat, from.ID)
}

// The process's active token can be stale when another instance updates the
// shared database. Do not serve ordinary updates using only in-memory config.
func (m *Manager) currentBot(ctx context.Context, token string) bool {
	m.mu.Lock()
	active := m.activeToken == token && token != ""
	m.mu.Unlock()
	if !active {
		return false
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cfg, err := m.store.ReadSettingsContext(query)
	return err == nil && cfg.TGBotEnabled && strings.TrimSpace(cfg.TGBotToken) == token
}

func (m *Manager) handleMessage(ctx context.Context, token string, msg *tgMessage) {
	chatID := msg.Chat.ID
	txt := strings.TrimSpace(msg.Text)
	if m.handleAdminMessage(ctx, token, msg, txt) {
		return
	}
	if !ownPrivateChat(msg.Chat, msg.From) || !m.currentBot(ctx, token) {
		return
	}

	if strings.HasPrefix(txt, "/bind") {
		if !directAdminMessage(msg) {
			return
		}
		parts := strings.Fields(txt)
		if len(parts) < 2 {
			m.sendHTML(ctx, token, chatID, msg.MessageID, "请在图床网页端「API 与客户端」生成绑定口令，然后发送：\n<code>/bind BD-XXXXXXXX</code>", nil)
			return
		}
		entry, ok := m.consumeBindCode(parts[1])
		if !ok {
			m.sendHTML(ctx, token, chatID, msg.MessageID, "❌ 绑定口令无效或已过期（有效期 5 分钟），请在网页端重新生成。", nil)
			return
		}
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := m.store.BindUserTelegramFromBot(query, token, entry.proof, chatID, msg.From.Username)
		cancel()
		if err != nil {
			m.sendHTML(ctx, token, chatID, msg.MessageID, "❌ 绑定未完成，请从网页重新生成口令。", nil)
			return
		}
		u, _ := m.store.GetUserByID(entry.userID)
		uname := ""
		if u != nil {
			uname = u.Username
		}
		m.sendHTML(ctx, token, chatID, msg.MessageID, fmt.Sprintf(
			"✅ <b>绑定成功！</b>\n当前关联图床账号：<b>%s</b>\n\n• 发送 /mode 可切换<b>默认转 WebP 压缩</b>或<b>默认保留原图</b>\n• 发送 /albums 可切换默认上传相册\n• 发送 /me 查看空间配额\n<i>(提示：在 TG 要传完全不损画质的原图，请选择「作为文件发送」)</i>",
			html.EscapeString(uname),
		), nil)
		return
	}

	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	u, account, err := m.store.ReadTGAccount(query, token, chatID)
	cancel()
	if err != nil {
		m.sendHTML(ctx, token, chatID, msg.MessageID,
			"🔒 当前 Telegram 尚未绑定图床账号。\n请先登录图床网页端 ➔ <b>「API 与分享」</b> ➔ 点击生成 TG 绑定口令，并在此发送 <code>/bind 口令</code>。",
			nil)
		return
	}

	canOrig := m.canOriginal != nil && m.canOriginal(u)
	isDefOrig := canOrig && u.Preferences.TGDefaultOriginal

	if strings.HasPrefix(txt, "/start") || strings.HasPrefix(txt, "/help") {
		modeDesc := "⚡ 默认转 WebP 压缩"
		if isDefOrig {
			modeDesc = "💎 默认保留无损原图 (净除 EXIF)"
		}
		help := fmt.Sprintf(
			"👋 已绑定账号：<b>%s</b>\n当前上传模式：<b>%s</b>\n\n<b>使用方式：</b>\n1️⃣ 直接发照片或发送图片文件即可入库并获取论坛链接（注：TG「照片」会被电报客户端预压缩，需 100%% 原画质请在 TG 选「以文件发送」）\n2️⃣ 直接发送纯图片/网页链接（或 <code>/fetch 链接</code>）即可自动识别并转存到图床（支持转发纯链接消息，单次最多 5 个）\n3️⃣ 单次临时覆盖：附带 <code>/raw</code> 强制原图，带 <code>/webp</code> 强制转 WebP，带 <code>#相册名</code> 归入指定相册\n\n<b>常用指令：</b>\n/fetch — 通过链接转存网络图片\n/mode — 切换默认原图 / 默认压缩模式\n/albums — 选择默认上传相册\n/me — 查看存储配额与统计",
			html.EscapeString(u.Username), modeDesc,
		)
		if u.Role == "admin" && m.adminMessageAllowed(ctx, token, msg) {
			help += "\n/admin — 站点管理"
		}
		m.sendHTML(ctx, token, chatID, msg.MessageID, help, nil)
		return
	}

	if strings.HasPrefix(txt, "/mode") {
		if !canOrig {
			m.sendHTML(ctx, token, chatID, msg.MessageID, "🔒 当前账号无原图直传权限，已由系统固定为 <b>WebP 自动压缩模式</b>。", nil)
			return
		}
		kb := map[string]any{
			"inline_keyboard": [][]map[string]string{
				{{"text": m.albumBtnLabel(!isDefOrig, "⚡ 默认转 WebP 压缩 (省空间)"), "callback_data": "mode:webp"}},
				{{"text": m.albumBtnLabel(isDefOrig, "💎 默认保留原图 (无损净除 EXIF)"), "callback_data": "mode:orig"}},
			},
		}
		m.sendHTML(ctx, token, chatID, msg.MessageID,
			"⚙️ <b>请选择 Telegram 上传默认处理模式：</b>\n<i>提示：在电报发图时若要保留 100% 原始体积，请在电报附件里选「以文件 (File) 发送」，避免电报客户端预先缩图。</i>",
			kb,
		)
		return
	}

	if strings.HasPrefix(txt, "/me") {
		if current, err := m.store.GetUserByID(u.ID); err == nil {
			u.ImageCount = current.ImageCount
		}
		quotaStr := "无限制"
		if u.QuotaBytes > 0 {
			quotaStr = humanBytes(u.QuotaBytes)
		}
		albumLabel := "未分类"
		if u.TGAlbumID > 0 {
			if al, err := m.store.GetAlbum(u.TGAlbumID); err == nil && al.UserID == u.ID {
				albumLabel = al.Name
			}
		}
		modeStr := "⚡ 默认转 WebP 压缩"
		if isDefOrig {
			modeStr = "💎 默认保留原图"
		}
		m.sendHTML(ctx, token, chatID, msg.MessageID, fmt.Sprintf(
			"📊 <b>账号概览 (%s)</b>\n• 图片数量：%d 张\n• 已用空间：%s / %s\n• 默认相册：%s\n• 上传模式：%s（发 /mode 可切换）",
			html.EscapeString(u.Username), u.ImageCount, humanBytes(u.UsedBytes), quotaStr, html.EscapeString(albumLabel), modeStr,
		), nil)
		return
	}

	if strings.HasPrefix(txt, "/albums") {
		albums, _ := m.store.ListAlbums(u.ID)
		rows := [][]map[string]string{
			{{"text": m.albumBtnLabel(u.TGAlbumID == 0, "未分类"), "callback_data": "album:0"}},
		}
		for _, a := range albums {
			label := fmt.Sprintf("%s (%d)", a.Name, a.ImageCount)
			rows = append(rows, []map[string]string{
				{"text": m.albumBtnLabel(u.TGAlbumID == a.ID, label), "callback_data": fmt.Sprintf("album:%d", a.ID)},
			})
		}
		m.sendHTML(ctx, token, chatID, msg.MessageID, "📂 请点击下方按钮选择 Telegram 上传的默认目标相册：", map[string]any{
			"inline_keyboard": rows,
		})
		return
	}

	// Check for incoming image (Photo, Animation GIF, or Image Document)
	var fileID, fileName string
	wantOriginal := isDefOrig

	if len(msg.Photo) > 0 {
		best := msg.Photo[len(msg.Photo)-1]
		fileID = best.FileID
		fileName = fmt.Sprintf("tg_%d.jpg", time.Now().Unix())
	} else if msg.Animation != nil {
		fileID = msg.Animation.FileID
		fileName = msg.Animation.FileName
		if fileName == "" {
			fileName = fmt.Sprintf("tg_%d.gif", time.Now().Unix())
		}
	} else if msg.Document != nil {
		ext := strings.ToLower(filepath.Ext(msg.Document.FileName))
		isImg := strings.HasPrefix(msg.Document.MimeType, "image/") || ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" || ext == ".gif"
		if isImg {
			fileID = msg.Document.FileID
			fileName = msg.Document.FileName
			if fileName == "" {
				fileName = fmt.Sprintf("tg_doc_%d%s", time.Now().Unix(), ext)
			}
		}
	}

	if fileID == "" {
		m.handleURLFetchMessage(ctx, token, msg, u, account, txt, canOrig, isDefOrig)
		return
	}

	caption := strings.TrimSpace(msg.Caption)
	if canOrig && (strings.Contains(caption, "/raw") || strings.Contains(caption, "/orig")) {
		wantOriginal = true
	} else if strings.Contains(caption, "/webp") {
		wantOriginal = false
	}

	targetAlbumID := u.TGAlbumID
	if strings.Contains(caption, "#") {
		albums, _ := m.store.ListAlbums(u.ID)
		for _, word := range strings.Fields(caption) {
			if strings.HasPrefix(word, "#") && len(word) > 1 {
				tag := strings.TrimPrefix(word, "#")
				for _, al := range albums {
					if strings.EqualFold(al.Name, tag) {
						targetAlbumID = al.ID
						break
					}
				}
			}
		}
	}

	rawBytes, err := m.downloadTGFile(ctx, token, fileID)
	if !m.currentBot(ctx, token) {
		return
	}
	query, cancel = context.WithTimeout(ctx, 3*time.Second)
	_, currentAccount, readErr := m.store.ReadTGAccount(query, token, chatID)
	cancel()
	if readErr != nil || currentAccount != account {
		return
	}
	if err != nil {
		m.sendHTML(ctx, token, chatID, msg.MessageID, "❌ 下载 Telegram 文件失败："+html.EscapeString(err.Error()), nil)
		return
	}

	img, err := m.onUpload(ctx, account, u, fileName, rawBytes, targetAlbumID, wantOriginal)
	if err != nil {
		m.sendHTML(ctx, token, chatID, msg.MessageID, tgUploadErrorText(err), nil)
		return
	}
	m.replyUploadedImage(ctx, token, chatID, msg.MessageID, img)
}

func tgUploadErrorText(err error) string {
	switch {
	case errors.Is(err, db.ErrImageCommitUnknown):
		return "⚠️ 无法确认是否已保存，请先检查图库，避免重复上传。"
	case errors.Is(err, imaging.ErrImageLimit):
		return "❌ 图片超过站点处理限制。"
	case errors.Is(err, ErrURLForbidden):
		return "🔒 当前站点未对您的账号开放网络链接转存功能。"
	case errors.Is(err, ErrURLInvalid):
		return "❌ 链接格式无效，仅支持 http:// 或 https:// 公网地址。"
	case errors.Is(err, ErrURLBlocked):
		return "❌ 目标地址不允许访问（已拦截内网或本机域名）。"
	case errors.Is(err, ErrURLNotImage):
		return "❌ 目标链接不是受支持的图片格式（JPG / PNG / WebP / GIF）。"
	case errors.Is(err, ErrURLNoOGImage):
		return "❌ 该网页未找到可提取的封面图（og:image / twitter:image）。"
	case errors.Is(err, ErrURLFetchFailed):
		return "❌ 无法拉取远端资源，可能超时、被防盗链拦截或目标站异常。"
	case errors.Is(err, ErrUploadBusy), errors.Is(err, context.DeadlineExceeded):
		return "❌ 暂时无法处理图片，请稍后重试。"
	default:
		return "❌ 上传处理失败，请稍后重试。"
	}
}

func (m *Manager) replyUploadedImage(ctx context.Context, token string, chatID, replyTo int64, img *model.Image) {
	savedInfo := humanBytes(img.SizeBytes)
	if img.OriginSizeBytes > img.SizeBytes {
		pct := (img.OriginSizeBytes - img.SizeBytes) * 100 / img.OriginSizeBytes
		if pct > 0 {
			savedInfo = fmt.Sprintf("%s (省 %d%%)", savedInfo, pct)
		}
	}

	reply := fmt.Sprintf(
		"✅ <b>上传成功</b> · <code>%s</code> · %s\n\n<b>Markdown</b>（点击复制）：\n<code>%s</code>\n\n<b>论坛 BBCode</b>（点击复制）：\n<code>%s</code>\n\n<b>图片直链</b>（点击复制）：\n<code>%s</code>\n\n<b>HTML</b>（点击复制）：\n<code>%s</code>",
		strings.ToUpper(img.Extension),
		savedInfo,
		html.EscapeString(img.Links.Markdown),
		html.EscapeString(img.Links.BBCode),
		html.EscapeString(img.Links.URL),
		html.EscapeString(img.Links.HTML),
	)

	kb := map[string]any{
		"inline_keyboard": [][]map[string]string{
			{
				{"text": "🔒 切换私有/公开", "callback_data": "vis:" + img.Key},
				{"text": "🗑️ 从图床彻底删除", "callback_data": "del:" + img.Key},
			},
		},
	}
	m.sendHTML(ctx, token, chatID, replyTo, reply, kb)
}

func (m *Manager) albumBtnLabel(active bool, name string) string {
	if active {
		return "✅ " + name
	}
	return "📁 " + name
}

func (m *Manager) downloadTGFile(ctx context.Context, token, fileID string) ([]byte, error) {
	raw, err := m.tgCall(ctx, token, "getFile", map[string]any{"file_id": fileID})
	if err != nil {
		return nil, fmt.Errorf("获取文件路径失败：%w", err)
	}
	var res struct {
		OK     bool `json:"ok"`
		Result struct {
			FilePath string `json:"file_path"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || !res.OK || res.Result.FilePath == "" {
		return nil, fmt.Errorf("获取文件路径失败")
	}
	dlURL := fmt.Sprintf("https://api.telegram.org/file/bot%s/%s", token, res.Result.FilePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return nil, fmt.Errorf("无法构建 Telegram 下载请求")
	}
	resp, err := m.httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Telegram 下载服务失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 105<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Telegram 下载响应失败")
	}
	return data, nil
}

func (m *Manager) handleCallback(ctx context.Context, token string, cb *tgCallbackQuery) {
	answer := func(text string) {
		_, _ = m.tgCall(ctx, token, "answerCallbackQuery", map[string]any{
			"callback_query_id": cb.ID,
			"text":              text,
		})
	}
	if m.handleAdminWriteCallback(ctx, token, cb, answer) || m.handleAdminCallback(ctx, token, cb, answer) {
		return
	}
	if cb.Message == nil {
		answer("消息上下文不存在")
		return
	}
	if !ownPrivateChat(cb.Message.Chat, &cb.From) {
		answer("仅限本人私聊操作")
		return
	}
	if !m.currentBot(ctx, token) {
		return
	}
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	u, account, err := m.store.ReadTGAccount(query, token, cb.Message.Chat.ID)
	cancel()
	if err != nil {
		answer("账号未绑定或不可用")
		return
	}

	if strings.HasPrefix(cb.Data, "mode:") {
		if m.canOriginal == nil || !m.canOriginal(u) {
			answer("当前账号无原图直传权限")
			return
		}
		if cb.Data != "mode:orig" && cb.Data != "mode:webp" {
			answer("无效的上传模式")
			return
		}
		wantOrig := cb.Data == "mode:orig"
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := m.store.SetTGAccountMode(query, account, wantOrig)
		cancel()
		if err != nil {
			answer("保存失败，请重新打开菜单")
			return
		}
		label := "⚡ 默认转 WebP 压缩"
		if wantOrig {
			label = "💎 默认保留无损原图 (净除 EXIF)"
		}
		answer("已切换为：" + label)
		m.sendHTML(ctx, token, cb.Message.Chat.ID, 0, "✅ 已将您的 Telegram 默认上传模式设为：<b>"+label+"</b>", nil)
		return
	}

	if strings.HasPrefix(cb.Data, "album:") {
		aid, err := strconv.ParseInt(strings.TrimPrefix(cb.Data, "album:"), 10, 64)
		if err != nil || aid < 0 {
			answer("无效的相册")
			return
		}
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		name, err := m.store.SetTGAccountAlbum(query, account, aid)
		cancel()
		if err != nil {
			answer("保存失败，请重新打开菜单")
			return
		}
		if aid == 0 {
			name = "未分类"
		}
		answer("已切换默认相册为：" + name)
		m.sendHTML(ctx, token, cb.Message.Chat.ID, 0, "✅ 已将默认上传相册切换为：<b>"+html.EscapeString(name)+"</b>", nil)
		return
	}

	if strings.HasPrefix(cb.Data, "del:") {
		key := strings.TrimPrefix(cb.Data, "del:")
		if err := m.onDelete(ctx, account, key); err != nil {
			answer("删除失败，请刷新后重试")
			return
		}
		answer("已从图库删除")
		_, _ = m.tgCall(ctx, token, "editMessageText", map[string]any{
			"chat_id":    cb.Message.Chat.ID,
			"message_id": cb.Message.MessageID,
			"text":       "🗑️ 该图片已从图库删除。",
		})
		return
	}

	if strings.HasPrefix(cb.Data, "vis:") {
		key := strings.TrimPrefix(cb.Data, "vis:")
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		newVis, err := m.onToggle(query, account, key)
		cancel()
		if err != nil {
			answer("切换失败，请刷新后重试")
			return
		}
		if newVis == "private" {
			answer("🔒 已设为仅自己登录可见（外部直链已封禁）")
		} else {
			answer("🌐 已恢复为公开外链")
		}
	}
}
