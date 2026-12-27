package tgbot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

const tgMaxFetchURLs = 5

type URLFetchHandler func(ctx context.Context, account db.TGAccount, u *model.User, rawURL string, albumID int64, wantOriginal bool) (*model.Image, error)
type CanURLFetchChecker func(u *model.User) bool

var (
	ErrURLInvalid     = errors.New("invalid remote url")
	ErrURLBlocked     = errors.New("blocked remote url")
	ErrURLNotImage    = errors.New("remote resource is not supported image")
	ErrURLNoOGImage   = errors.New("page has no og image")
	ErrURLFetchFailed = errors.New("remote fetch failed")
	ErrURLForbidden   = errors.New("url fetch forbidden")
)

func (m *Manager) SetURLFetch(onFetch URLFetchHandler, canFetch CanURLFetchChecker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onURLFetch = onFetch
	m.canURLFetch = canFetch
}

func (m *Manager) urlFetchHandlers() (URLFetchHandler, CanURLFetchChecker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.onURLFetch, m.canURLFetch
}

func cleanCandidateURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	low := strings.ToLower(raw)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return "", false
	}
	raw = strings.TrimRight(raw, ",.;:!?)]}>，。；：！？）》】」』'\"")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return raw, true
}

// parseURLFetchMessage distinguishes explicit /fetch commands from bare URL
// messages. Bare auto-detection only fires when every whitespace-delimited
// token is an http(s) URL, /raw, /orig, /webp, or #album tag.
func parseURLFetchMessage(text string) (urls []string, explicit bool, rawMod *bool, albumTag string, ok bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, false, nil, "", false
	}
	tokens := strings.Fields(text)
	if len(tokens) == 0 {
		return nil, false, nil, "", false
	}

	first := tokens[0]
	if first == "/fetch" || strings.HasPrefix(first, "/fetch@") {
		explicit = true
		text = text[len(first):]
		tokens = tokens[1:]
	} else if strings.HasPrefix(first, "/") && first != "/raw" && first != "/orig" && first != "/webp" {
		return nil, false, nil, "", false
	}

	seen := make(map[string]struct{}, len(tokens))
	// Only explicit commands allow a multi-word tag. Preserve the original
	// spacing until a URL or modifier ends the name.
	inAlbum := false
	for _, tok := range tokens {
		gap, rest, _ := strings.Cut(text, tok)
		text = rest
		switch tok {
		case "/raw", "/orig":
			inAlbum = false
			v := true
			rawMod = &v
			continue
		case "/webp":
			inAlbum = false
			v := false
			rawMod = &v
			continue
		}
		if strings.HasPrefix(tok, "#") {
			if tok == "#" || albumTag != "" {
				return nil, explicit, nil, "", explicit
			}
			albumTag = tok[1:]
			inAlbum = explicit
			continue
		}
		if cleaned, valid := cleanCandidateURL(tok); valid {
			inAlbum = false
			if _, dup := seen[cleaned]; !dup {
				seen[cleaned] = struct{}{}
				urls = append(urls, cleaned)
			}
			continue
		}
		if !inAlbum {
			return nil, explicit, nil, "", explicit
		}
		albumTag += gap + tok
	}

	if explicit {
		return urls, true, rawMod, albumTag, true
	}
	if len(urls) == 0 {
		return nil, false, nil, "", false
	}
	return urls, false, rawMod, albumTag, true
}

func (m *Manager) handleURLFetchMessage(ctx context.Context, token string, msg *tgMessage, u *model.User, account db.TGAccount, txt string, canOrig, isDefOrig bool) bool {
	urls, explicit, rawMod, albumTag, ok := parseURLFetchMessage(txt)
	if !ok {
		return false
	}
	onFetch, canFetch := m.urlFetchHandlers()
	if onFetch == nil || (canFetch != nil && !canFetch(u)) {
		if explicit {
			m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, "🔒 当前站点未对您的账号开放网络链接转存功能。", nil)
			return true
		}
		return false
	}
	if explicit && len(urls) == 0 {
		m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID,
			"用法：直接发送图片链接或网页链接即可自动识别转存，或发送：\n<code>/fetch https://example.com/pic.jpg</code>\n<i>可选参数：附加 <code>/raw</code>、<code>/webp</code> 或 <code>#相册名</code>（单条消息最多 5 个链接）</i>",
			nil)
		return true
	}

	wantOriginal := isDefOrig
	if rawMod != nil {
		if *rawMod && canOrig {
			wantOriginal = true
		} else if !*rawMod {
			wantOriginal = false
		}
	}

	targetAlbumID := u.TGAlbumID
	if albumTag != "" {
		albums, err := m.store.ListAlbums(u.ID)
		if err != nil {
			m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, "❌ 相册查询失败，未转存，请稍后重试。", nil)
			return true
		}
		targetAlbumID = 0
		for _, al := range albums {
			if strings.EqualFold(al.Name, albumTag) {
				if targetAlbumID != 0 {
					m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, "❌ 相册名不唯一，未转存，请先重命名。", nil)
					return true
				}
				targetAlbumID = al.ID
			}
		}
		if targetAlbumID <= 0 {
			m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, "❌ 指定的相册不存在，未转存，请检查相册名。", nil)
			return true
		}
	}

	if len(urls) > tgMaxFetchURLs {
		urls = urls[:tgMaxFetchURLs]
		m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, fmt.Sprintf("ℹ️ 单条消息最多转存 %d 个链接，已自动截取前 %d 个。", tgMaxFetchURLs, tgMaxFetchURLs), nil)
	}

	for _, rawURL := range urls {
		if !m.currentBot(ctx, token) {
			return true
		}
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		currentUser, currentAccount, readErr := m.store.ReadTGAccount(query, token, msg.Chat.ID)
		cancel()
		if readErr != nil || currentAccount != account {
			return true
		}
		if canFetch != nil && !canFetch(currentUser) {
			if explicit {
				m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, "🔒 当前站点未对您的账号开放网络链接转存功能。", nil)
			}
			return true
		}
		img, err := onFetch(ctx, account, currentUser, rawURL, targetAlbumID, wantOriginal)
		if err != nil {
			m.sendHTML(ctx, token, msg.Chat.ID, msg.MessageID, tgUploadErrorText(err), nil)
			continue
		}
		m.replyUploadedImage(ctx, token, msg.Chat.ID, msg.MessageID, img)
	}
	return true
}
