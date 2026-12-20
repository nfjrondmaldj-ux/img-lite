package security

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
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

// GenerateBuiltin sends only raster pixels, not answer text or glyph labels.
func (m *CaptchaManager) GenerateBuiltin() (id string, pngDataURL string) {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	code := make([]byte, 4)
	for i := range code {
		code[i] = chars[randInt(len(chars))]
	}
	img := drawCaptcha(code)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", ""
	}
	id = randID(18)

	now := time.Now().Unix()
	m.mu.Lock()
	m.cleanupLocked(now)
	m.items[id] = captchaEntry{
		answer:    strings.ToLower(string(code)),
		expiresAt: now + 300, // 5 minutes
	}
	m.mu.Unlock()

	return id, "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func drawCaptcha(code []byte) *image.RGBA {
	const width, height = 132, 42
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{241, 245, 249, 255}), image.Point{}, draw.Src)
	ink := []color.RGBA{{67, 56, 202, 255}, {14, 116, 144, 255}, {109, 40, 217, 255}, {4, 120, 87, 255}}
	for i, ch := range code {
		glyph := image.NewRGBA(image.Rect(0, 0, 8, 14))
		d := font.Drawer{Dst: glyph, Src: image.NewUniform(ink[randInt(len(ink))]), Face: basicfont.Face7x13, Dot: fixed.P(0, 11)}
		d.DrawString(string(ch))
		x, y := 15+i*26+randInt(7), 4+randInt(9)
		xdraw.NearestNeighbor.Scale(img, image.Rect(x, y, x+16+randInt(4), y+28), glyph, glyph.Bounds(), draw.Over, nil)
	}
	line := color.RGBA{148, 163, 184, 255}
	for range 3 {
		y0, y1 := randInt(height), randInt(height)
		for x := range width {
			img.SetRGBA(x, y0+(y1-y0)*x/width, line)
		}
	}
	for range 40 {
		img.SetRGBA(randInt(width), randInt(height), line)
	}
	return img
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
