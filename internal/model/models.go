package model

import (
	"encoding/json"

	"img-lite/internal/clientip"
)

type BootConfig struct {
	Driver     string `json:"driver"` // "sqlite" or "mysql"
	SQLitePath string `json:"sqlite_path"`
	MySQLHost  string `json:"mysql_host,omitempty"`
	MySQLPort  int    `json:"mysql_port,omitempty"`
	MySQLDB    string `json:"mysql_db,omitempty"`
	MySQLUser  string `json:"mysql_user,omitempty"`
	MySQLPass  string `json:"mysql_pass,omitempty"`
	SecretKey  string `json:"secret_key"`
}

type ImageResources struct {
	GIFFrames   int    `json:"gif_frames,omitempty"`
	GIFWork     uint64 `json:"gif_work,omitempty"`
	Mode        string `json:"mode"`
	MaxPixels   uint64 `json:"max_pixels"`
	MaxSide     int    `json:"max_side"`
	MemoryMiB   int    `json:"memory_mib"`
	QueueSize   int    `json:"queue_size"`
	WaitSeconds int    `json:"wait_seconds"`
}

type SystemSettings struct {
	ImageResources        ImageResources  `json:"image_resources"`
	InvalidImageResources json.RawMessage `json:"-"`
	Proxy                 clientip.Config `json:"proxy"`
	ImageDomainMode       string          `json:"image_domain_mode"`
	ImageBaseURL          string          `json:"image_base_url"`
	SiteName              string          `json:"site_name"`
	SiteURL               string          `json:"site_url"`
	AllowGuestUpload      bool            `json:"allow_guest_upload"`
	AllowRegister         bool            `json:"allow_register"`
	RequireInvite         bool            `json:"require_invite"`
	OriginalUploadPolicy  string          `json:"original_upload_policy"` // "whitelist", "all_users", "admin_only"
	URLFetchPolicy        string          `json:"url_fetch_policy"`       // "off", "admin_only", "users", "all"
	DefaultQuotaMB        int64           `json:"default_quota_mb"`
	MaxUploadSizeMB       int64           `json:"max_upload_size_mb"`
	PathTemplate          string          `json:"path_template"` // e.g. "{Y}/{m}/{d}/{uniq}"
	DefaultStrategyID     int64           `json:"default_strategy_id"`
	ConvertToWebP         bool            `json:"convert_to_webp"`
	ImageQuality          int             `json:"image_quality"` // 1-100, default 85

	// Watermark
	WatermarkEnabled  bool   `json:"watermark_enabled"`
	WatermarkType     string `json:"watermark_type"` // "text" or "image"
	WatermarkText     string `json:"watermark_text"`
	WatermarkPosition string `json:"watermark_position"` // "bottom-right", "bottom-left", "top-right", "top-left", "center"
	WatermarkOpacity  int    `json:"watermark_opacity"`  // 10-100
	WatermarkSize     int    `json:"watermark_size"`     // font px or logo width %
	WatermarkColor    string `json:"watermark_color"`    // "#ffffff"

	// Referer Anti-Hotlink
	HotlinkMode       string `json:"hotlink_mode"` // "off", "whitelist", "blacklist"
	HotlinkAllowEmpty bool   `json:"hotlink_allow_empty"`
	HotlinkDomains    string `json:"hotlink_domains"`

	// Guest Rate Limits, Expiry & IP Blacklist
	GuestMaxUploadMB int64  `json:"guest_max_upload_mb"`
	GuestPerMinLimit int    `json:"guest_per_min_limit"`
	GuestPerDayLimit int    `json:"guest_per_day_limit"`
	GuestExpireDays  int    `json:"guest_expire_days"` // 0 = never expire
	BlockedIPs       string `json:"blocked_ips"`

	// Content Moderation (Local QR Blocker + Cloud AI Vision Moderation)
	BlockQRCodeScope string `json:"block_qrcode_scope"` // "off", "guest", "non_admin"
	AIModScope       string `json:"ai_mod_scope"`       // "off", "guest", "non_admin"
	AIModEndpoint    string `json:"ai_mod_endpoint"`    // OpenAI-compatible base URL, e.g. https://api.openai.com/v1
	AIModAPIKey      string `json:"ai_mod_api_key"`
	AIModModel       string `json:"ai_mod_model"`
	AIModPrompt      string `json:"ai_mod_prompt"`
	AIModFailOpen    bool   `json:"ai_mod_fail_open"`

	// Captcha & SMTP Email Verification
	CaptchaProvider      string `json:"captcha_provider"` // "off", "builtin", "turnstile"
	CaptchaOnRegister    bool   `json:"captcha_on_register"`
	CaptchaOnGuestUpload bool   `json:"captcha_on_guest_upload"`
	TurnstileSiteKey     string `json:"turnstile_site_key"`
	TurnstileSecretKey   string `json:"turnstile_secret_key"`

	EmailVerifyRequired bool   `json:"email_verify_required"`
	EmailAllowedDomains string `json:"email_allowed_domains"`
	SMTPHost            string `json:"smtp_host"`
	SMTPPort            int    `json:"smtp_port"`
	SMTPUser            string `json:"smtp_user"`
	SMTPPass            string `json:"smtp_pass"`
	SMTPFrom            string `json:"smtp_from"`
	SMTPTLSMode         string `json:"smtp_tls_mode"` // "ssl" (465) or "starttls" (587/25)

	// Telegram Bot
	TGBotEnabled        bool   `json:"tg_bot_enabled"`
	TGBotToken          string `json:"tg_bot_token"`
	TGBotWriteEpoch     string `json:"tg_bot_write_epoch,omitempty"` // internal; changes only with the Bot configuration
	TGAdminEnabled      bool   `json:"tg_admin_enabled"`
	TGAdminEpoch        string `json:"tg_admin_epoch,omitempty"` // server-managed; rotates on policy changes
	TGAdminWriteEnabled bool   `json:"tg_admin_write_enabled"`
	TGAdminWriteEpoch   string `json:"tg_admin_write_epoch,omitempty"` // invalidates pending confirmations
}

func (cfg SystemSettings) AllowsOriginal(u *User) bool {
	if u == nil {
		return false
	}
	if u.Role == "admin" {
		return true
	}
	switch cfg.OriginalUploadPolicy {
	case "all_users":
		return true
	case "admin_only":
		return false
	default: // whitelist
		return u.AllowOriginal
	}
}

func (cfg SystemSettings) AllowsURLFetch(u *User) bool {
	switch cfg.URLFetchPolicy {
	case "off":
		return false
	case "admin_only":
		return u != nil && u.Role == "admin"
	case "all":
		return u != nil || cfg.AllowGuestUpload
	case "users":
		return u != nil
	default:
		return false
	}
}

const DefaultAIModPrompt = `你是一个严格的图床内容安全审核员。请检查图片是否包含以下违规内容：
1. 色情、裸露或露骨成人内容 (NSFW)；
2. 赌博、博彩、色情引流、刷单诈骗等贴片文字小广告；
3. 血腥暴恐或违法违禁画面。
如果图片正常安全，仅输出 JSON：{"safe":true,"reason":""}
如果包含上述违规内容，仅输出 JSON：{"safe":false,"reason":"简短违规原因"}`

func DefaultSettings() SystemSettings {
	return SystemSettings{
		SiteName:             "Img-Lite 图床",
		SiteURL:              "",
		AllowGuestUpload:     false,
		AllowRegister:        false,
		RequireInvite:        true,
		OriginalUploadPolicy: "whitelist",
		URLFetchPolicy:       "users",
		DefaultQuotaMB:       2048,
		MaxUploadSizeMB:      100,
		PathTemplate:         "{Y}/{m}/{d}/{uniq}",
		DefaultStrategyID:    1,
		ConvertToWebP:        true,
		ImageQuality:         85,
		WatermarkEnabled:     false,
		WatermarkType:        "text",
		WatermarkText:        "",
		WatermarkPosition:    "bottom-right",
		WatermarkOpacity:     65,
		WatermarkSize:        24,
		WatermarkColor:       "#ffffff",
		HotlinkMode:          "off",
		HotlinkAllowEmpty:    true,
		HotlinkDomains:       "",

		GuestMaxUploadMB: 5,
		GuestPerMinLimit: 5,
		GuestPerDayLimit: 30,
		GuestExpireDays:  0,
		BlockedIPs:       "",

		BlockQRCodeScope: "off",
		AIModScope:       "off",
		AIModEndpoint:    "https://api.openai.com/v1",
		AIModModel:       "gpt-4o-mini",
		AIModPrompt:      DefaultAIModPrompt,
		AIModFailOpen:    true,

		CaptchaProvider:      "builtin",
		CaptchaOnRegister:    true,
		CaptchaOnGuestUpload: false,

		EmailVerifyRequired: false,
		EmailAllowedDomains: "",
		SMTPPort:            465,
		SMTPTLSMode:         "ssl",

		TGBotEnabled: false,
	}
}

type UserPreferences struct {
	DefaultFormat     string `json:"default_format"` // "markdown", "bbcode", "url", "html", "md_thumb", "bb_thumb"
	AutoCopy          bool   `json:"auto_copy"`
	Theme             string `json:"theme"`               // "system", "light", "dark"
	TGDefaultOriginal bool   `json:"tg_default_original"` // true = default lossless original on TG (if permitted)
}

type User struct {
	ID                int64           `json:"id"`
	Username          string          `json:"username"`
	Email             string          `json:"email"`
	PasswordHash      string          `json:"-"`
	Role              string          `json:"role"` // "admin" or "user"
	QuotaBytes        int64           `json:"quota_bytes"`
	UsedBytes         int64           `json:"used_bytes"`
	DefaultStrategyID int64           `json:"default_strategy_id"`
	AllowOriginal     bool            `json:"allow_original"`
	TGChatID          int64           `json:"tg_chat_id"`
	TGUsername        string          `json:"tg_username"`
	TGAlbumID         int64           `json:"tg_album_id"`
	Status            string          `json:"status"` // "active" or "disabled"
	Preferences       UserPreferences `json:"preferences"`
	ImageCount        int64           `json:"image_count"`
	CreatedAt         int64           `json:"created_at"`
}

type InviteCode struct {
	ID         int64  `json:"id"`
	Code       string `json:"code"`
	QuotaBytes int64  `json:"quota_bytes"`
	MaxUses    int    `json:"max_uses"`
	UsedCount  int    `json:"used_count"`
	ExpiresAt  int64  `json:"expires_at"` // 0 = never
	CreatedBy  int64  `json:"created_by"`
	CreatedAt  int64  `json:"created_at"`
}

type StrategyConfig struct {
	// Local
	LocalRoot string `json:"local_root,omitempty"`

	// S3 Compatible (R2 / AWS / MinIO / B2 / OSS / COS)
	Endpoint       string `json:"endpoint,omitempty"`
	Region         string `json:"region,omitempty"`
	Bucket         string `json:"bucket,omitempty"`
	AccessKey      string `json:"access_key,omitempty"`
	SecretKey      string `json:"secret_key,omitempty"`
	ForcePathStyle bool   `json:"force_path_style,omitempty"`
	BasePrefix     string `json:"base_prefix,omitempty"`

	// SFTP
	SFTPHost       string `json:"sftp_host,omitempty"`
	SFTPPort       int    `json:"sftp_port,omitempty"`
	SFTPUser       string `json:"sftp_user,omitempty"`
	SFTPAuthType   string `json:"sftp_auth_type,omitempty"` // "password" or "key"
	SFTPPassword   string `json:"sftp_password,omitempty"`
	SFTPPrivateKey string `json:"sftp_private_key,omitempty"`
	SFTPPassphrase string `json:"sftp_passphrase,omitempty"`
	SFTPRoot       string `json:"sftp_root,omitempty"`

	// WebDAV
	WebDAVURL      string `json:"webdav_url,omitempty"`
	WebDAVUser     string `json:"webdav_user,omitempty"`
	WebDAVPassword string `json:"webdav_password,omitempty"`
	WebDAVRoot     string `json:"webdav_root,omitempty"`
}

type Strategy struct {
	ID           int64          `json:"id"`
	Name         string         `json:"name"`
	Driver       string         `json:"driver"`   // "local", "s3", "sftp", "webdav"
	URLMode      string         `json:"url_mode"` // "proxy" or "direct"
	CustomDomain string         `json:"custom_domain"`
	IsDefault    bool           `json:"is_default"`
	AdminOnly    bool           `json:"admin_only"`
	Config       StrategyConfig `json:"config"`
	CreatedAt    int64          `json:"created_at"`
}

type Album struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ImageCount  int64  `json:"image_count"`
	CoverKey    string `json:"cover_key"`
	CoverThumb  string `json:"cover_thumb,omitempty"`
	CreatedAt   int64  `json:"created_at"`
}

type AlbumShare struct {
	ID           int64  `json:"id"`
	AlbumID      int64  `json:"album_id"`
	AlbumName    string `json:"album_name,omitempty"`
	UserID       int64  `json:"user_id"`
	Code         string `json:"code"`
	HasPassword  bool   `json:"has_password"`
	PasswordHash string `json:"-"`
	ExpiresAt    int64  `json:"expires_at"` // 0 = never
	Views        int64  `json:"views"`
	CreatedAt    int64  `json:"created_at"`
}

type ImageLinks struct {
	URL              string `json:"url"`
	HTML             string `json:"html"`
	BBCode           string `json:"bbcode"`
	Markdown         string `json:"markdown"`
	MarkdownWithLink string `json:"markdown_with_link"`
	BBCodeWithThumb  string `json:"bbcode_with_thumb"`
	ThumbnailURL     string `json:"thumbnail_url"`
}

type Image struct {
	ID              int64      `json:"id"`
	Key             string     `json:"key"`
	UserID          int64      `json:"user_id"`
	Username        string     `json:"username,omitempty"`
	AlbumID         int64      `json:"album_id"`
	AlbumName       string     `json:"album_name,omitempty"`
	StrategyID      int64      `json:"strategy_id"`
	StrategyName    string     `json:"strategy_name,omitempty"`
	OriginName      string     `json:"origin_name"`
	StoredPath      string     `json:"stored_path"`
	MimeType        string     `json:"mime_type"`
	Extension       string     `json:"extension"`
	Width           int        `json:"width"`
	Height          int        `json:"height"`
	SizeBytes       int64      `json:"size_bytes"`
	OriginSizeBytes int64      `json:"origin_size_bytes"`
	MD5             string     `json:"md5"`
	SHA1            string     `json:"sha1"`
	Visibility      string     `json:"visibility"` // "public" or "private"
	UploaderIP      string     `json:"uploader_ip"`
	CreatedAt       int64      `json:"created_at"`
	Links           ImageLinks `json:"links"`
}

type APIToken struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"user_id"`
	Name        string `json:"name"`
	TokenPrefix string `json:"token_prefix"`
	TokenHash   string `json:"-"`
	LastUsedAt  int64  `json:"last_used_at"`
	CreatedAt   int64  `json:"created_at"`
}
