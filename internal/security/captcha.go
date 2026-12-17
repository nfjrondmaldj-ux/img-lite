package security

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type captchaEntry struct {
	answer    string
	expiresAt int64
}

type CaptchaManager struct {
	mu    sync.Mutex
	items map[string]captchaEntry
}

func NewCaptchaManager() *CaptchaManager {
	return &CaptchaManager{
		items: make(map[string]captchaEntry),
	}
}

func randInt(max int) int {
	if max <= 0 {
		return 0
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	return (int(b[0])<<8 | int(b[1])) % max
}

func randID(n int) string {
	const chars = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

func (m *CaptchaManager) cleanupLocked(now int64) {
	if len(m.items) < 64 {
		return
	}
	for k, v := range m.items {
		if now > v.expiresAt {
			delete(m.items, k)
		}
	}
}

// GenerateBuiltin creates a zero-dependency SVG graphic captcha challenge.
func (m *CaptchaManager) GenerateBuiltin() (id string, svgDataURL string) {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	code := make([]byte, 4)
	for i := range code {
		code[i] = chars[randInt(len(chars))]
	}
	ans := string(code)
	id = randID(18)

	now := time.Now().Unix()
	m.mu.Lock()
	m.cleanupLocked(now)
	m.items[id] = captchaEntry{
		answer:    strings.ToLower(ans),
		expiresAt: now + 300, // 5 minutes
	}
	m.mu.Unlock()

	colors := []string{"#4f46e5", "#0891b2", "#7c3aed", "#059669", "#db2777", "#d97706"}
	var sb strings.Builder
	sb.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="132" height="42" viewBox="0 0 132 42">`)
	sb.WriteString(`<rect width="132" height="42" rx="8" fill="#f1f5f9"/>`)

	// Interference Bezier curves
	for i := 0; i < 4; i++ {
		c := colors[randInt(len(colors))]
		sb.WriteString(fmt.Sprintf(
			`<path d="M%d %d Q %d %d, %d %d" stroke="%s" stroke-width="1.4" stroke-opacity="0.45" fill="none"/>`,
			randInt(25), randInt(42), 40+randInt(50), randInt(42), 105+randInt(27), randInt(42), c,
		))
	}
	// Speckle dots
	for i := 0; i < 18; i++ {
		c := colors[randInt(len(colors))]
		sb.WriteString(fmt.Sprintf(
			`<circle cx="%d" cy="%d" r="1.2" fill="%s" fill-opacity="0.4"/>`,
			randInt(130), randInt(40), c,
		))
	}
	// Rotated characters
	for i, ch := range ans {
		x := 18 + i*26 + randInt(5)
		y := 27 + randInt(6) - 3
		rot := randInt(34) - 17
		c := colors[randInt(len(colors))]
		sb.WriteString(fmt.Sprintf(
			`<text x="%d" y="%d" fill="%s" font-family="monospace, sans-serif" font-size="22" font-weight="bold" transform="rotate(%d %d %d)">%c</text>`,
			x, y, c, rot, x, y-6, ch,
		))
	}
	sb.WriteString(`</svg>`)

	b64 := base64.StdEncoding.EncodeToString([]byte(sb.String()))
	return id, "data:image/svg+xml;base64," + b64
}

// VerifyBuiltin consumes and checks a single-use captcha ID.
func (m *CaptchaManager) VerifyBuiltin(id, userInput string) bool {
	id = strings.TrimSpace(id)
	userInput = strings.ToLower(strings.TrimSpace(userInput))
	if id == "" || userInput == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.items[id]
	delete(m.items, id) // Single-use consumption prevents replay attacks
	if !ok || time.Now().Unix() > entry.expiresAt {
		return false
	}
	return entry.answer == userInput
}

// VerifyTurnstile validates a Cloudflare Turnstile token against Cloudflare's siteverify endpoint.
func VerifyTurnstile(ctx context.Context, secretKey, token, remoteIP string) error {
	secretKey = strings.TrimSpace(secretKey)
	token = strings.TrimSpace(token)
	if secretKey == "" {
		return fmt.Errorf("未配置 Turnstile Secret Key")
	}
	if token == "" {
		return fmt.Errorf("请先完成人机验证")
	}
	form := url.Values{}
	form.Set("secret", secretKey)
	form.Set("response", token)
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://challenges.cloudflare.com/turnstile/v0/siteverify", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return fmt.Errorf("人机验证服务连接失败: %w", err)
	}
	defer resp.Body.Close()

	var res struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || !res.Success {
		return fmt.Errorf("人机验证未通过，请刷新重试")
	}
	return nil
}
