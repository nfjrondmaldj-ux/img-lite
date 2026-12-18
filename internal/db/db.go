package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"

	"img-lite/internal/model"
)

type Store struct {
	mu      sync.RWMutex
	db      *sql.DB
	driver  string
	dataDir string
	boot    model.BootConfig
}

func LoadOrInitBoot(dataDir string) (model.BootConfig, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return model.BootConfig{}, err
	}
	bootPath := filepath.Join(dataDir, "boot.json")
	if raw, err := os.ReadFile(bootPath); err == nil {
		var cfg model.BootConfig
		if err := json.Unmarshal(raw, &cfg); err == nil && cfg.SecretKey != "" {
			if cfg.Driver == "" {
				cfg.Driver = "sqlite"
			}
			if cfg.SQLitePath == "" {
				legacyPath := filepath.Join(dataDir, "lsky-lite.db")
				if _, stErr := os.Stat(legacyPath); stErr == nil {
					cfg.SQLitePath = legacyPath
				} else {
					cfg.SQLitePath = filepath.Join(dataDir, "img-lite.db")
				}
			}
			return cfg, nil
		}
	}
	sec := make([]byte, 32)
	if _, err := rand.Read(sec); err != nil {
		return model.BootConfig{}, err
	}
	defaultDB := filepath.Join(dataDir, "img-lite.db")
	if _, stErr := os.Stat(filepath.Join(dataDir, "lsky-lite.db")); stErr == nil {
		defaultDB = filepath.Join(dataDir, "lsky-lite.db")
	}
	cfg := model.BootConfig{
		Driver:     "sqlite",
		SQLitePath: defaultDB,
		SecretKey:  hex.EncodeToString(sec),
	}
	if err := SaveBoot(dataDir, cfg); err != nil {
		return model.BootConfig{}, err
	}
	return cfg, nil
}

func SaveBoot(dataDir string, cfg model.BootConfig) error {
	bootPath := filepath.Join(dataDir, "boot.json")
	tmp := bootPath + ".tmp"
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, bootPath)
}

func BuildMySQLDSN(host string, port int, dbName, user, pass string) string {
	if port <= 0 {
		port = 3306
	}
	return fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=false&timeout=10s&readTimeout=30s&writeTimeout=30s",
		user, pass, host, port, dbName)
}

func OpenRaw(cfg model.BootConfig) (*sql.DB, error) {
	if cfg.Driver == "mysql" {
		dsn := BuildMySQLDSN(cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDB, cfg.MySQLUser, cfg.MySQLPass)
		conn, err := sql.Open("mysql", dsn)
		if err != nil {
			return nil, err
		}
		conn.SetMaxOpenConns(25)
		conn.SetMaxIdleConns(5)
		conn.SetConnMaxLifetime(5 * time.Minute)
		if err := conn.Ping(); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(8000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)", filepath.ToSlash(cfg.SQLitePath))
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1) // Single writer prevents SQLITE_BUSY under concurrent uploads
	conn.SetMaxIdleConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func NewStore(dataDir string) (*Store, error) {
	boot, err := LoadOrInitBoot(dataDir)
	if err != nil {
		return nil, err
	}
	conn, err := OpenRaw(boot)
	if err != nil {
		return nil, err
	}
	s := &Store{
		db:      conn,
		driver:  boot.Driver,
		dataDir: dataDir,
		boot:    boot,
	}
	if err := MigrateSchema(conn, boot.Driver); err != nil {
		conn.Close()
		return nil, err
	}
	if err := s.EnsureDefaultStrategy(); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) DB() *sql.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db
}

func (s *Store) Driver() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.driver
}

func (s *Store) Boot() model.BootConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.boot
}

func (s *Store) DataDir() string {
	return s.dataDir
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func MigrateSchema(conn *sql.DB, driver string) error {
	autoID := "INTEGER PRIMARY KEY AUTOINCREMENT"
	engineSuffix := ""
	if driver == "mysql" {
		autoID = "BIGINT PRIMARY KEY AUTO_INCREMENT"
		engineSuffix = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"
	}

	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS settings (
			k VARCHAR(128) PRIMARY KEY,
			v TEXT NOT NULL,
			updated_at BIGINT NOT NULL
		)%s`, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS strategies (
			id %s,
			name VARCHAR(128) NOT NULL,
			driver VARCHAR(32) NOT NULL,
			url_mode VARCHAR(32) NOT NULL DEFAULT 'proxy',
			custom_domain VARCHAR(255) NOT NULL DEFAULT '',
			is_default INTEGER NOT NULL DEFAULT 0,
			admin_only INTEGER NOT NULL DEFAULT 0,
			config_json TEXT NOT NULL,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS users (
			id %s,
			username VARCHAR(64) NOT NULL UNIQUE,
			email VARCHAR(191) NOT NULL UNIQUE,
			password_hash VARCHAR(255) NOT NULL,
			role VARCHAR(32) NOT NULL DEFAULT 'user',
			quota_bytes BIGINT NOT NULL DEFAULT 2147483648,
			used_bytes BIGINT NOT NULL DEFAULT 0,
			default_strategy_id BIGINT NOT NULL DEFAULT 0,
			allow_original INTEGER NOT NULL DEFAULT 0,
			tg_chat_id BIGINT NOT NULL DEFAULT 0,
			tg_username VARCHAR(128) NOT NULL DEFAULT '',
			tg_album_id BIGINT NOT NULL DEFAULT 0,
			status VARCHAR(32) NOT NULL DEFAULT 'active',
			preferences_json TEXT NOT NULL,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS invite_codes (
			id %s,
			code VARCHAR(64) NOT NULL UNIQUE,
			quota_bytes BIGINT NOT NULL,
			max_uses INTEGER NOT NULL DEFAULT 1,
			used_count INTEGER NOT NULL DEFAULT 0,
			expires_at BIGINT NOT NULL DEFAULT 0,
			created_by BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS albums (
			id %s,
			user_id BIGINT NOT NULL,
			name VARCHAR(128) NOT NULL,
			description VARCHAR(512) NOT NULL DEFAULT '',
			cover_key VARCHAR(64) NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS album_shares (
			id %s,
			album_id BIGINT NOT NULL,
			user_id BIGINT NOT NULL,
			code VARCHAR(64) NOT NULL UNIQUE,
			password_hash VARCHAR(255) NOT NULL DEFAULT '',
			expires_at BIGINT NOT NULL DEFAULT 0,
			views BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS images (
			id %s,
			img_key VARCHAR(64) NOT NULL UNIQUE,
			user_id BIGINT NOT NULL DEFAULT 0,
			album_id BIGINT NOT NULL DEFAULT 0,
			strategy_id BIGINT NOT NULL,
			origin_name VARCHAR(255) NOT NULL,
			stored_path VARCHAR(191) NOT NULL UNIQUE,
			mime_type VARCHAR(64) NOT NULL,
			extension VARCHAR(16) NOT NULL,
			width INTEGER NOT NULL DEFAULT 0,
			height INTEGER NOT NULL DEFAULT 0,
			size_bytes BIGINT NOT NULL DEFAULT 0,
			origin_size_bytes BIGINT NOT NULL DEFAULT 0,
			md5 VARCHAR(64) NOT NULL DEFAULT '',
			sha1 VARCHAR(64) NOT NULL DEFAULT '',
			visibility VARCHAR(16) NOT NULL DEFAULT 'public',
			uploader_ip VARCHAR(64) NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS api_tokens (
			id %s,
			user_id BIGINT NOT NULL,
			name VARCHAR(128) NOT NULL,
			token_prefix VARCHAR(32) NOT NULL,
			token_hash VARCHAR(128) NOT NULL UNIQUE,
			last_used_at BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),
	}

	for _, q := range stmts {
		if _, err := conn.Exec(q); err != nil {
			return fmt.Errorf("schema migration failed: %w\nSQL: %s", err, q)
		}
	}

	indexes := []string{
		`CREATE INDEX idx_images_user_created ON images(user_id, created_at)`,
		`CREATE INDEX idx_images_album ON images(album_id)`,
		`CREATE INDEX idx_albums_user ON albums(user_id)`,
	}
	for _, idx := range indexes {
		_, err := conn.Exec(idx)
		if err != nil {
			low := strings.ToLower(err.Error())
			if !strings.Contains(low, "already exists") && !strings.Contains(low, "duplicate key") {
				// Ignore harmless index-already-exists errors across dialects
				_ = err
			}
		}
	}

	// Incremental column migration for existing databases
	_, _ = conn.Exec(`ALTER TABLE users ADD COLUMN allow_original INTEGER NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE users ADD COLUMN tg_chat_id BIGINT NOT NULL DEFAULT 0`)
	_, _ = conn.Exec(`ALTER TABLE users ADD COLUMN tg_username VARCHAR(128) NOT NULL DEFAULT ''`)
	_, _ = conn.Exec(`ALTER TABLE users ADD COLUMN tg_album_id BIGINT NOT NULL DEFAULT 0`)
	return nil
}

func (s *Store) EnsureDefaultStrategy() error {
	conn := s.DB()
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM strategies`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	cfg := model.StrategyConfig{
		LocalRoot: filepath.ToSlash(filepath.Join(s.dataDir, "uploads")),
	}
	raw, _ := json.Marshal(cfg)
	_, err := conn.Exec(
		`INSERT INTO strategies (name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at)
		 VALUES (?, 'local', 'proxy', '', 1, 0, ?, ?)`,
		"默认本地存储", string(raw), time.Now().Unix(),
	)
	return err
}

func (s *Store) IsInitialized() (bool, error) {
	var count int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *Store) GetSettings() model.SystemSettings {
	cfg, _ := s.ReadSettings()
	return cfg
}

// Only the persisted resource field is decoded independently of site settings.
type persistedSettings struct {
	*model.SystemSettings
	Resources json.RawMessage `json:"image_resources,omitempty"`
}

// ReadSettings distinguishes a new installation from unreadable settings.
// Never persist a fallback snapshot over an existing configuration.
func (s *Store) ReadSettings() (model.SystemSettings, error) {
	cfg := model.DefaultSettings()
	var raw string
	err := s.DB().QueryRow(`SELECT v FROM settings WHERE k = 'system'`).Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return cfg, err
	}
	if err == nil {
		stored := persistedSettings{SystemSettings: &cfg}
		if err = json.Unmarshal([]byte(raw), &stored); err != nil {
			return model.DefaultSettings(), err
		}
		if stored.Resources != nil {
			// A missing field is legacy; explicit null or an incomplete zero value is not.
			var resources struct {
				model.ImageResources
				QueueSize *int `json:"queue_size"`
			}
			if json.Unmarshal(stored.Resources, &resources) != nil || resources.QueueSize == nil {
				cfg.InvalidImageResources = stored.Resources
			} else {
				resources.ImageResources.QueueSize = *resources.QueueSize
				cfg.ImageResources = resources.ImageResources
				if cfg.ImageResources == (model.ImageResources{}) {
					cfg.InvalidImageResources = stored.Resources
				}
			}
		}
	}
	if cfg.PathTemplate == "" {
		cfg.PathTemplate = "{Y}/{m}/{d}/{uniq}"
	}
	if cfg.ImageQuality <= 0 || cfg.ImageQuality > 100 {
		cfg.ImageQuality = 85
	}
	if cfg.MaxUploadSizeMB <= 0 {
		cfg.MaxUploadSizeMB = 100
	}
	if cfg.OriginalUploadPolicy == "" {
		cfg.OriginalUploadPolicy = "whitelist"
	}
	if cfg.GuestMaxUploadMB <= 0 {
		cfg.GuestMaxUploadMB = 5
	}
	if cfg.CaptchaProvider == "" {
		cfg.CaptchaProvider = "builtin"
	}
	if cfg.BlockQRCodeScope == "" {
		cfg.BlockQRCodeScope = "off"
	}
	if cfg.AIModScope == "" {
		cfg.AIModScope = "off"
	}
	if cfg.AIModPrompt == "" {
		cfg.AIModPrompt = model.DefaultAIModPrompt
	}
	if cfg.SMTPPort <= 0 {
		cfg.SMTPPort = 465
	}
	if cfg.SMTPTLSMode == "" {
		cfg.SMTPTLSMode = "ssl"
	}
	return cfg, nil
}

func (s *Store) SaveSettings(cfg model.SystemSettings) error {
	stored := persistedSettings{SystemSettings: &cfg}
	if cfg.InvalidImageResources == nil && cfg.ImageResources != (model.ImageResources{}) {
		var err error
		stored.Resources, err = json.Marshal(cfg.ImageResources)
		if err != nil {
			return err
		}
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if bad := cfg.InvalidImageResources; bad != nil {
		if !json.Valid(bad) {
			return fmt.Errorf("invalid raw image resource JSON")
		}
		// Marshal would compact RawMessage and escape HTML, changing the repair revision.
		raw = append(raw[:len(raw)-1], `,"image_resources":`...)
		raw = append(raw, bad...)
		raw = append(raw, '}')
	}
	now := time.Now().Unix()
	if s.Driver() == "mysql" {
		_, err = s.DB().Exec(
			`INSERT INTO settings (k, v, updated_at) VALUES ('system', ?, ?)
			 ON DUPLICATE KEY UPDATE v = VALUES(v), updated_at = VALUES(updated_at)`,
			string(raw), now,
		)
		return err
	}
	_, err = s.DB().Exec(
		`INSERT INTO settings (k, v, updated_at) VALUES ('system', ?, ?)
		 ON CONFLICT(k) DO UPDATE SET v = excluded.v, updated_at = excluded.updated_at`,
		string(raw), now,
	)
	return err
}

// MigrateToMySQL copies every table from the active SQLite DB into the target MySQL database
// preserving all IDs and hot-swaps the Store connection upon verification.
func (s *Store) MigrateToMySQL(host string, port int, dbName, user, pass string) (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.driver == "mysql" {
		return nil, fmt.Errorf("当前已经运行在 MySQL 引擎上")
	}

	targetCfg := s.boot
	targetCfg.Driver = "mysql"
	targetCfg.MySQLHost = strings.TrimSpace(host)
	if port <= 0 {
		port = 3306
	}
	targetCfg.MySQLPort = port
	targetCfg.MySQLDB = strings.TrimSpace(dbName)
	targetCfg.MySQLUser = strings.TrimSpace(user)
	targetCfg.MySQLPass = pass

	dst, err := OpenRaw(targetCfg)
	if err != nil {
		return nil, fmt.Errorf("连接 MySQL 失败: %w", err)
	}
	if err := MigrateSchema(dst, "mysql"); err != nil {
		dst.Close()
		return nil, err
	}

	// Ensure target MySQL tables do not already contain conflicting user data
	var existingUsers int
	if err := dst.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&existingUsers); err != nil {
		dst.Close()
		return nil, err
	}
	if existingUsers > 0 {
		dst.Close()
		return nil, fmt.Errorf("目标 MySQL 数据库已包含用户数据，请使用一个空数据库进行迁移")
	}

	tables := []struct {
		name string
		cols []string
	}{
		{"settings", []string{"k", "v", "updated_at"}},
		{"strategies", []string{"id", "name", "driver", "url_mode", "custom_domain", "is_default", "admin_only", "config_json", "created_at"}},
		{"users", []string{"id", "username", "email", "password_hash", "role", "quota_bytes", "used_bytes", "default_strategy_id", "allow_original", "tg_chat_id", "tg_username", "tg_album_id", "status", "preferences_json", "created_at"}},
		{"invite_codes", []string{"id", "code", "quota_bytes", "max_uses", "used_count", "expires_at", "created_by", "created_at"}},
		{"albums", []string{"id", "user_id", "name", "description", "cover_key", "created_at"}},
		{"album_shares", []string{"id", "album_id", "user_id", "code", "password_hash", "expires_at", "views", "created_at"}},
		{"images", []string{"id", "img_key", "user_id", "album_id", "strategy_id", "origin_name", "stored_path", "mime_type", "extension", "width", "height", "size_bytes", "origin_size_bytes", "md5", "sha1", "visibility", "uploader_ip", "created_at"}},
		{"api_tokens", []string{"id", "user_id", "name", "token_prefix", "token_hash", "last_used_at", "created_at"}},
	}

	tx, err := dst.Begin()
	if err != nil {
		dst.Close()
		return nil, err
	}

	counts := make(map[string]int, len(tables))
	for _, tbl := range tables {
		if _, err := tx.Exec("DELETE FROM " + tbl.name); err != nil {
			tx.Rollback()
			dst.Close()
			return nil, fmt.Errorf("清理目标表 %s 失败: %w", tbl.name, err)
		}
		colList := strings.Join(tbl.cols, ", ")
		rows, err := s.db.Query("SELECT " + colList + " FROM " + tbl.name)
		if err != nil {
			tx.Rollback()
			dst.Close()
			return nil, fmt.Errorf("读取源表 %s 失败: %w", tbl.name, err)
		}

		placeholders := make([]string, len(tbl.cols))
		for i := range placeholders {
			placeholders[i] = "?"
		}
		insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tbl.name, colList, strings.Join(placeholders, ", "))

		n := 0
		for rows.Next() {
			vals := make([]any, len(tbl.cols))
			ptrs := make([]any, len(tbl.cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				tx.Rollback()
				dst.Close()
				return nil, err
			}
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					vals[i] = string(b)
				}
			}
			if _, err := tx.Exec(insertSQL, vals...); err != nil {
				rows.Close()
				tx.Rollback()
				dst.Close()
				return nil, fmt.Errorf("写入表 %s 失败: %w", tbl.name, err)
			}
			n++
		}
		rows.Close()
		counts[tbl.name] = n
	}

	if err := tx.Commit(); err != nil {
		dst.Close()
		return nil, err
	}

	if err := SaveBoot(s.dataDir, targetCfg); err != nil {
		dst.Close()
		return nil, fmt.Errorf("保存 boot.json 失败: %w", err)
	}

	oldDB := s.db
	s.db = dst
	s.driver = "mysql"
	s.boot = targetCfg
	_ = oldDB.Close()
	return counts, nil
}
