package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"modernc.org/sqlite"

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

// SQLite can reopen a physical connection after dropping an idle or broken
// one. Recheck the published backend after entering WAL on every open, not
// just when the Store starts. A live WAL handle excludes a concurrent cutover.
type sqliteConnector struct {
	sqlite             sqlite.Driver
	dsn, dataDir, path string
}

func (c *sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := c.sqlite.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	if c.dataDir != "" {
		var boot model.BootConfig
		raw, err := os.ReadFile(filepath.Join(c.dataDir, "boot.json"))
		if err != nil || json.Unmarshal(raw, &boot) != nil || boot.SecretKey == "" ||
			(boot.Driver != "" && boot.Driver != "sqlite") || (boot.SQLitePath != "" && boot.SQLitePath != c.path) {
			conn.Close()
			return nil, errors.New("数据库配置已变更或无法读取，请重启")
		}
	}
	return conn, nil
}

func (c *sqliteConnector) Driver() driver.Driver { return &c.sqlite }

func OpenRaw(cfg model.BootConfig) (*sql.DB, error) {
	return openDatabase(cfg, "")
}

func openDatabase(cfg model.BootConfig, dataDir string) (*sql.DB, error) {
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
	conn := sql.OpenDB(&sqliteConnector{dsn: dsn, dataDir: dataDir, path: cfg.SQLitePath})
	conn.SetMaxOpenConns(1) // Single writer prevents SQLITE_BUSY under concurrent uploads
	conn.SetMaxIdleConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// Older releases could leave references to deleted or reassigned albums.
const clearStaleTGAlbums = `UPDATE users SET tg_album_id = 0
    WHERE tg_album_id <> 0 AND NOT EXISTS (
        SELECT 1 FROM albums WHERE albums.id = users.tg_album_id AND albums.user_id = users.id
    )`

func NewStore(dataDir string) (*Store, error) {
	boot, err := LoadOrInitBoot(dataDir)
	if err != nil {
		return nil, err
	}
	conn, err := openDatabase(boot, dataDir)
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
	if _, err := conn.Exec(clearStaleTGAlbums); err != nil {
		conn.Close()
		return nil, fmt.Errorf("清理失效的 Telegram 默认相册失败: %w", err)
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
			tg_admin_revision BIGINT NOT NULL DEFAULT 0,
			tg_target_revision BIGINT NOT NULL DEFAULT 0,
			status VARCHAR(32) NOT NULL DEFAULT 'active',
			preferences_json TEXT NOT NULL,
			created_at BIGINT NOT NULL
		)%s`, autoID, engineSuffix),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS tg_admin_audit (
			id %s,
			actor_id BIGINT NOT NULL,
			target_id BIGINT NOT NULL,
			action VARCHAR(16) NOT NULL,
			old_value VARCHAR(32) NOT NULL,
			new_value VARCHAR(32) NOT NULL,
			result VARCHAR(16) NOT NULL,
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
		`CREATE INDEX idx_users_tg_chat ON users(tg_chat_id)`,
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
	// Do not start with an incomplete authorization schema. A duplicate-column
	// error is expected for new or already migrated databases.
	if _, err := conn.Exec(`ALTER TABLE users ADD COLUMN tg_admin_revision BIGINT NOT NULL DEFAULT 0`); err != nil {
		rows, verifyErr := conn.Query(`SELECT tg_admin_revision FROM users WHERE 1 = 0`)
		if verifyErr != nil {
			return fmt.Errorf("Telegram authorization migration: %w", err)
		}
		rows.Close()
	}
	if _, err := conn.Exec(`ALTER TABLE users ADD COLUMN tg_target_revision BIGINT NOT NULL DEFAULT 0`); err != nil {
		rows, verifyErr := conn.Query(`SELECT tg_target_revision FROM users WHERE 1 = 0`)
		if verifyErr != nil {
			return fmt.Errorf("Telegram target revision migration: %w", err)
		}
		rows.Close()
	}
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
	return s.ReadSettingsContext(context.Background())
}

func (s *Store) ReadSettingsContext(ctx context.Context) (model.SystemSettings, error) {
	cfg, _, err := s.ReadSettingsForUpdate(ctx)
	return cfg, err
}

var ErrSettingsChanged = errors.New("settings changed since read")

var ErrSettingsAdminRequired = errors.New("current active administrator required")

// SettingsSnapshot is a server-side comparison, never an HTTP revision.
type SettingsSnapshot struct {
	conn   *sql.DB
	raw    string
	exists bool
}

func (s *Store) ReadSettingsForUpdate(ctx context.Context) (model.SystemSettings, SettingsSnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := SettingsSnapshot{conn: s.db}
	err := s.db.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`).Scan(&snap.raw)
	if err != nil && err != sql.ErrNoRows {
		return model.DefaultSettings(), SettingsSnapshot{}, err
	}
	snap.exists = err == nil
	cfg, err := decodeSettings(snap)
	if err != nil {
		return cfg, SettingsSnapshot{}, err
	}
	return cfg, snap, nil
}

func decodeSettings(snap SettingsSnapshot) (model.SystemSettings, error) {
	cfg := model.DefaultSettings()
	if snap.exists {
		// Only a missing policy inherits the legacy users default. In particular,
		// JSON null would otherwise leave a preinitialized string unchanged.
		stored := struct {
			persistedSettings
			Policy json.RawMessage `json:"url_fetch_policy"`
		}{persistedSettings: persistedSettings{SystemSettings: &cfg}}
		if err := json.Unmarshal([]byte(snap.raw), &stored); err != nil {
			return model.DefaultSettings(), err
		}
		if stored.Policy != nil {
			var policy string
			if json.Unmarshal(stored.Policy, &policy) != nil {
				policy = "off"
			}
			cfg.URLFetchPolicy = policy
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

func encodeSettings(cfg model.SystemSettings) ([]byte, error) {
	stored := persistedSettings{SystemSettings: &cfg}
	if cfg.InvalidImageResources == nil && cfg.ImageResources != (model.ImageResources{}) {
		var err error
		stored.Resources, err = json.Marshal(cfg.ImageResources)
		if err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if bad := cfg.InvalidImageResources; bad != nil {
		if !json.Valid(bad) {
			return nil, fmt.Errorf("invalid raw image resource JSON")
		}
		// Marshal would compact RawMessage and escape HTML, changing the repair revision.
		raw = append(raw[:len(raw)-1], `,"image_resources":`...)
		raw = append(raw, bad...)
		raw = append(raw, '}')
	}
	return raw, nil
}

// SaveSettings applies a change only to the exact row on which the caller's
// validation was based. Competing processes share the database lock, not a
// server mutex. A stale request is never retried with different settings.
func (s *Store) SaveSettings(ctx context.Context, snap SettingsSnapshot, cfg model.SystemSettings) error {
	return s.saveSettings(ctx, snap, cfg, 0)
}

// SaveSettingsAsAdmin serializes authorization with demotion or disablement
// across server processes. It acquires the settings lock before the user lock,
// in the same order as Telegram's account-write transaction.
func (s *Store) SaveSettingsAsAdmin(ctx context.Context, snap SettingsSnapshot, cfg model.SystemSettings, actorID int64) error {
	if actorID <= 0 {
		return ErrSettingsAdminRequired
	}
	return s.saveSettings(ctx, snap, cfg, actorID)
}

func (s *Store) saveSettings(ctx context.Context, snap SettingsSnapshot, cfg model.SystemSettings, actorID int64) error {
	previous, err := decodeSettings(snap)
	if err != nil {
		return err
	}
	// This generation belongs to the settings store. In particular, disabling
	// and re-enabling the same token cannot revive an in-flight ordinary write.
	cfg.TGBotWriteEpoch = previous.TGBotWriteEpoch
	if cfg.TGBotEnabled != previous.TGBotEnabled || strings.TrimSpace(cfg.TGBotToken) != strings.TrimSpace(previous.TGBotToken) {
		cfg.TGBotWriteEpoch = rand.Text()
	}
	raw, err := encodeSettings(cfg)
	if err != nil {
		return err
	}
	// Pin the settings write to the active database through completion so
	// migration cannot copy an older policy and then accept this write.
	s.mu.RLock()
	defer s.mu.RUnlock()
	if snap.conn == nil || snap.conn != s.db {
		return ErrSettingsChanged
	}
	var opts *sql.TxOptions
	lock := ""
	if s.driver == "mysql" {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
		lock = " FOR UPDATE"
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.driver != "mysql" {
		// Take the SQLite writer lock before reading, even for a missing row.
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	}
	var current string
	err = tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`+lock).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if (err == nil) != snap.exists || current != snap.raw {
		return ErrSettingsChanged
	}
	if actorID != 0 {
		if err := requireActiveAdmin(ctx, tx, lock, actorID); err != nil {
			return err
		}
	}
	if s.driver == "mysql" {
		// The preceding SELECT holds the metadata lock. A nontransactional
		// table cannot promise the same row lock across SELECT and UPDATE.
		table, want := "settings", 1
		if actorID != 0 {
			table, want = "users", 2
		}
		var transactional int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings', ?) AND ENGINE = 'InnoDB'`, table).Scan(&transactional); err != nil {
			return err
		}
		if transactional != want {
			return errors.New("settings transaction requires InnoDB tables")
		}
		// Check the encoded byte count against the actual column, including
		// installations where the default TEXT column has been widened.
		var capacity int64
		if err := tx.QueryRowContext(ctx, `SELECT CHARACTER_OCTET_LENGTH FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'settings' AND COLUMN_NAME = 'v'`).Scan(&capacity); err != nil {
			return err
		}
		if int64(len(raw)) > capacity {
			return errors.New("站点配置超过 MySQL 字段容量，未保存")
		}
	}
	if !snap.exists {
		_, err = tx.ExecContext(ctx, `INSERT INTO settings (k,v,updated_at) VALUES ('system',?,?)`, string(raw), time.Now().Unix())
	} else if current != string(raw) {
		_, err = tx.ExecContext(ctx, `UPDATE settings SET v = ?, updated_at = ? WHERE k = 'system'`, string(raw), time.Now().Unix())
	}
	if err != nil {
		return err
	}
	// Non-strict connections may report success for a truncated write.
	// Keep the original row locked until its replacement is verified.
	if s.driver == "mysql" {
		var stored string
		if err := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system' FOR UPDATE`).Scan(&stored); err != nil {
			return err
		}
		if stored != string(raw) {
			return errors.New("MySQL 站点配置回读不一致，未保存")
		}
	}
	return tx.Commit()
}

func requireActiveAdmin(ctx context.Context, tx *sql.Tx, lock string, actorID int64) error {
	var role, status string
	err := tx.QueryRowContext(ctx, `SELECT role, status FROM users WHERE id = ?`+lock, actorID).Scan(&role, &status)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (role != "admin" || status != "active")) {
		return ErrSettingsAdminRequired
	}
	return err
}

// MigrateToMySQL copies the SQLite source under a native exclusive lock,
// which prevents other SQLite connections from overlapping the cutover.
func (s *Store) MigrateToMySQL(host string, port int, dbName, user, pass string) (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.driver == "mysql" {
		return nil, fmt.Errorf("当前已经运行在 MySQL 引擎上")
	}
	ctx := context.Background()
	source, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	// Never return a connection with a changed locking mode or manual
	// transaction to the pool. Closing this physical connection also
	// releases the SQLite lock on every error path, without replacing s.db.
	defer source.Raw(func(any) error { return driver.ErrBadConn })
	if _, err := source.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		return nil, err
	}
	var mode string
	if err := source.QueryRowContext(ctx, `PRAGMA locking_mode = EXCLUSIVE`).Scan(&mode); err != nil || mode != "exclusive" {
		return nil, errors.New("无法取得 SQLite 独占迁移锁")
	}
	if _, err := source.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		return nil, errors.New("无法独占 SQLite；请关闭其他连接后再迁移")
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

	// Deleted IDs are still referenced by sessions and immutable audit rows.
	// Preserve SQLite's high-water mark, not just the highest surviving ID.
	// ALTER TABLE implicitly commits on MySQL: do it before the copy transaction.
	var high int64
	if err := source.QueryRowContext(ctx, `SELECT MAX(COALESCE((SELECT MAX(seq) FROM sqlite_sequence WHERE name='users'),0), COALESCE((SELECT MAX(id) FROM users),0))`).Scan(&high); err != nil {
		dst.Close()
		return nil, fmt.Errorf("读取用户编号上限失败: %w", err)
	}
	if high < 0 || high == 1<<63-1 {
		dst.Close()
		return nil, errors.New("用户编号超出迁移范围")
	}
	if high > 0 {
		next := fmt.Sprintf("%d", high+1)
		if _, err := dst.Exec(`ALTER TABLE users AUTO_INCREMENT = ` + next); err != nil {
			dst.Close()
			return nil, fmt.Errorf("保留用户编号失败: %w", err)
		}
		// SHOW CREATE reflects the live value, unlike cached table statistics.
		var name, ddl string
		if err := dst.QueryRow(`SHOW CREATE TABLE users`).Scan(&name, &ddl); err != nil || !strings.Contains(ddl+" ", " AUTO_INCREMENT="+next+" ") {
			dst.Close()
			return nil, errors.New("无法验证迁移后的用户编号")
		}
	}

	tables := []struct {
		name string
		cols []string
	}{
		{"settings", []string{"k", "v", "updated_at"}},
		{"strategies", []string{"id", "name", "driver", "url_mode", "custom_domain", "is_default", "admin_only", "config_json", "created_at"}},
		{"users", []string{"id", "username", "email", "password_hash", "role", "quota_bytes", "used_bytes", "default_strategy_id", "allow_original", "tg_chat_id", "tg_username", "tg_album_id", "tg_admin_revision", "tg_target_revision", "status", "preferences_json", "created_at"}},
		{"tg_admin_audit", []string{"id", "actor_id", "target_id", "action", "old_value", "new_value", "result", "created_at"}},
		{"invite_codes", []string{"id", "code", "quota_bytes", "max_uses", "used_count", "expires_at", "created_by", "created_at"}},
		{"albums", []string{"id", "user_id", "name", "description", "cover_key", "created_at"}},
		{"album_shares", []string{"id", "album_id", "user_id", "code", "password_hash", "expires_at", "views", "created_at"}},
		{"images", []string{"id", "img_key", "user_id", "album_id", "strategy_id", "origin_name", "stored_path", "mime_type", "extension", "width", "height", "size_bytes", "origin_size_bytes", "md5", "sha1", "visibility", "uploader_ip", "created_at"}},
		{"api_tokens", []string{"id", "user_id", "name", "token_prefix", "token_hash", "last_used_at", "created_at"}},
	}

	// Pin the copy to a strict session, even when the MySQL server defaults
	// to accepting truncated values. Discard it instead of returning a
	// connection with different sql_mode settings to the application pool.
	copyConn, err := dst.Conn(ctx)
	if err != nil {
		dst.Close()
		return nil, err
	}
	defer copyConn.Raw(func(any) error { return driver.ErrBadConn })
	if _, err := copyConn.ExecContext(ctx, `SET SESSION sql_mode = CONCAT_WS(',', NULLIF(@@SESSION.sql_mode, ''), 'STRICT_ALL_TABLES')`); err != nil {
		dst.Close()
		return nil, fmt.Errorf("无法启用 MySQL 迁移严格模式: %w", err)
	}
	var strict int
	if err := copyConn.QueryRowContext(ctx, `SELECT FIND_IN_SET('STRICT_ALL_TABLES', @@SESSION.sql_mode)`).Scan(&strict); err != nil || strict < 1 {
		dst.Close()
		return nil, errors.New("无法验证 MySQL 迁移严格模式")
	}
	tx, err := copyConn.BeginTx(ctx, nil)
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
		rows, err := source.QueryContext(ctx, "SELECT "+colList+" FROM "+tbl.name)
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

		// Even strict MySQL can trim excess VARCHAR spaces. The first
		// column is the primary key (settings.k or id) in every copy plan.
		verifySQL := "SELECT " + colList + " FROM " + tbl.name + " WHERE " + tbl.cols[0] + " = ?"
		copied := make([]string, len(tbl.cols))
		dest := make([]any, len(tbl.cols))
		for i := range copied {
			dest[i] = &copied[i]
		}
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
			if err := tx.QueryRowContext(ctx, verifySQL, vals[0]).Scan(dest...); err != nil {
				rows.Close()
				tx.Rollback()
				dst.Close()
				return nil, fmt.Errorf("回读目标表 %s 失败: %w", tbl.name, err)
			}
			// These tables contain only non-null text and integer columns.
			// Compare bytes, not database collation; never log the values.
			for i, v := range vals {
				if v == nil || copied[i] != fmt.Sprint(v) {
					rows.Close()
					tx.Rollback()
					dst.Close()
					return nil, fmt.Errorf("迁移校验失败：%s.%s 与源库不一致", tbl.name, tbl.cols[i])
				}
			}
			n++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			tx.Rollback()
			dst.Close()
			return nil, fmt.Errorf("读取源表 %s 失败: %w", tbl.name, err)
		}
		rows.Close()
		counts[tbl.name] = n
	}

	if _, err := tx.Exec(clearStaleTGAlbums); err != nil {
		tx.Rollback()
		dst.Close()
		return nil, fmt.Errorf("清理失效的 Telegram 默认相册失败: %w", err)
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
