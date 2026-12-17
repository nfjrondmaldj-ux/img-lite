package security

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"

	"img-lite/internal/model"
)

type emailCodeItem struct {
	code      string
	sentAt    int64
	expiresAt int64
	attempts  int
}

type EmailCodeManager struct {
	mu      sync.Mutex
	byEmail map[string]emailCodeItem
	byIP    map[string][]int64
}

func NewEmailCodeManager() *EmailCodeManager {
	return &EmailCodeManager{
		byEmail: make(map[string]emailCodeItem),
		byIP:    make(map[string][]int64),
	}
}

func CheckEmailDomainAllowed(email, allowedDomains string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	atIdx := strings.LastIndexByte(email, '@')
	if atIdx <= 0 || atIdx == len(email)-1 {
		return fmt.Errorf("请输入有效的邮箱地址")
	}
	domain := email[atIdx+1:]
	allowedDomains = strings.TrimSpace(allowedDomains)
	if allowedDomains == "" {
		return nil
	}
	rules := strings.FieldsFunc(allowedDomains, func(c rune) bool {
		return c == '\n' || c == '\r' || c == ',' || c == ';' || c == ' '
	})
	if len(rules) == 0 {
		return nil
	}
	for _, r := range rules {
		r = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(r)), "@")
		if r != "" && domain == r {
			return nil
		}
	}
	return fmt.Errorf("当前仅支持使用以下后缀的邮箱注册: %s", strings.Join(rules, ", "))
}

func (m *EmailCodeManager) PrepareCode(email, ip string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	now := time.Now().Unix()

	m.mu.Lock()
	defer m.mu.Unlock()

	if prev, ok := m.byEmail[email]; ok && now-prev.sentAt < 60 {
		return "", fmt.Errorf("发送过于频繁，请 %d 秒后再试", 60-(now-prev.sentAt))
	}

	// Per-IP hourly anti-bombing limit (max 8 emails/hour per IP)
	cutoff := now - 3600
	recent := []int64{}
	for _, ts := range m.byIP[ip] {
		if ts > cutoff {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= 8 {
		m.byIP[ip] = recent
		return "", fmt.Errorf("当前 IP 发送邮件次数过多，请 1 小时后再试")
	}
	m.byIP[ip] = append(recent, now)

	code := fmt.Sprintf("%06d", randInt(1000000))
	m.byEmail[email] = emailCodeItem{
		code:      code,
		sentAt:    now,
		expiresAt: now + 600, // 10 minutes
		attempts:  0,
	}
	return code, nil
}

func (m *EmailCodeManager) VerifyCode(email, code string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	code = strings.TrimSpace(code)
	if email == "" || code == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.byEmail[email]
	if !ok || time.Now().Unix() > item.expiresAt {
		delete(m.byEmail, email)
		return false
	}
	if item.code != code {
		item.attempts++
		if item.attempts >= 5 {
			delete(m.byEmail, email)
		} else {
			m.byEmail[email] = item
		}
		return false
	}
	delete(m.byEmail, email)
	return true
}

func SendSMTPMail(cfg model.SystemSettings, toEmail, subject, htmlBody string) error {
	host := strings.TrimSpace(cfg.SMTPHost)
	port := cfg.SMTPPort
	if port <= 0 {
		port = 465
	}
	user := strings.TrimSpace(cfg.SMTPUser)
	pass := cfg.SMTPPass
	from := strings.TrimSpace(cfg.SMTPFrom)
	if from == "" {
		from = user
	}
	if host == "" || from == "" {
		return fmt.Errorf("后台尚未配置完整的 SMTP 发信参数")
	}

	// JoinHostPort adds IPv6 brackets; also accept existing bracketed settings.
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && strings.Contains(host, ":") {
		host = host[1 : len(host)-1]
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	msg := strings.Join([]string{
		fmt.Sprintf("From: %s <%s>", cfg.SiteName, from),
		fmt.Sprintf("To: %s", toEmail),
		fmt.Sprintf("Subject: %s", subject),
		"MIME-Version: 1.0",
		"Content-Type: text/html; charset=UTF-8",
		"",
		htmlBody,
	}, "\r\n")

	var auth smtp.Auth
	if user != "" && pass != "" {
		auth = smtp.PlainAuth("", user, pass, host)
	}

	tlsCfg := &tls.Config{ServerName: host}

	if cfg.SMTPTLSMode == "ssl" || port == 465 {
		dialer := &net.Dialer{Timeout: 15 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return fmt.Errorf("SMTP SSL 连接失败: %w", err)
		}
		defer conn.Close()
		client, err := smtp.NewClient(conn, host)
		if err != nil {
			return err
		}
		defer client.Close()
		if auth != nil {
			if err := client.Auth(auth); err != nil {
				return fmt.Errorf("SMTP 认证失败: %w", err)
			}
		}
		if err := client.Mail(from); err != nil {
			return err
		}
		if err := client.Rcpt(toEmail); err != nil {
			return err
		}
		wc, err := client.Data()
		if err != nil {
			return err
		}
		if _, err := wc.Write([]byte(msg)); err != nil {
			wc.Close()
			return err
		}
		if err := wc.Close(); err != nil {
			return err
		}
		return client.Quit()
	}

	// STARTTLS (587 / 25)
	conn, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return fmt.Errorf("SMTP 连接失败: %w", err)
	}
	defer conn.Close()
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("STARTTLS 握手失败: %w", err)
		}
	}
	if auth != nil {
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(toEmail); err != nil {
		return err
	}
	wc, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write([]byte(msg)); err != nil {
		wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return client.Quit()
}
