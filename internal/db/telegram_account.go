package db

import (
	"context"
	"database/sql"

	"strings"

	"img-lite/internal/model"
)

// TGAccount identifies the live Bot and bound user when an ordinary update
// started. It is opaque outside this package and must be rechecked at commit.
type TGAccount struct {
	conn                     *sql.DB
	userID, chatID, revision int64
	epoch                    string
}

// TGBindProof covers the Bot generation and account state at code creation.
type TGBindProof struct {
	conn             *sql.DB
	userID, revision int64
	epoch            string
}

func (s *Store) ReadTGBindProof(ctx context.Context, token string, userID int64) (TGBindProof, error) {
	if token == "" || userID <= 0 {
		return TGBindProof{}, sql.ErrNoRows
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	proof := TGBindProof{conn: s.db, userID: userID}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT u.tg_admin_revision, cfg.v FROM users u CROSS JOIN settings cfg
		WHERE cfg.k = 'system' AND u.id = ? AND u.status = 'active'`, userID).Scan(&proof.revision, &raw)
	if err != nil {
		return TGBindProof{}, err
	}
	cfg, err := decodeSettings(SettingsSnapshot{raw: raw, exists: true})
	if err != nil {
		return TGBindProof{}, err
	}
	if !cfg.TGBotEnabled || strings.TrimSpace(cfg.TGBotToken) != token {
		return TGBindProof{}, sql.ErrNoRows
	}
	proof.epoch = cfg.TGBotWriteEpoch
	return proof, nil
}

func (s *Store) ReadTGAccount(ctx context.Context, token string, chatID int64) (*model.User, TGAccount, error) {
	if chatID <= 0 || token == "" {
		return nil, TGAccount{}, sql.ErrNoRows
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	account := TGAccount{conn: s.db, chatID: chatID}
	var raw string
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userSelectCols+`, tg_admin_revision, cfg.v
  FROM users u CROSS JOIN settings cfg WHERE cfg.k = 'system' AND u.tg_chat_id = ? AND u.status = 'active'
  AND NOT EXISTS (SELECT 1 FROM users other WHERE other.tg_chat_id = u.tg_chat_id AND other.id <> u.id)`, chatID), &account.revision, &raw)
	if err != nil {
		return nil, TGAccount{}, err
	}
	cfg, err := decodeSettings(SettingsSnapshot{raw: raw, exists: true})
	if err != nil {
		return nil, TGAccount{}, err
	}
	if !cfg.TGBotEnabled || strings.TrimSpace(cfg.TGBotToken) != token {
		return nil, TGAccount{}, sql.ErrNoRows
	}
	account.userID, account.epoch = u.ID, cfg.TGBotWriteEpoch
	return u, account, nil
}

// Caller owns s.mu.RLock and the transaction. The settings row is locked
// before any user or resource rows and remains locked through the commit.
func (s *Store) lockTGAccount(ctx context.Context, tx *sql.Tx, lock string, account TGAccount) (model.SystemSettings, *model.User, error) {
	if account.conn == nil || account.conn != s.db {
		return model.SystemSettings{}, nil, sql.ErrNoRows
	}
	if s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return model.SystemSettings{}, nil, err
		}
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`+lock).Scan(&raw); err != nil {
		return model.SystemSettings{}, nil, err
	}
	cfg, err := decodeSettings(SettingsSnapshot{raw: raw, exists: true})
	if err != nil {
		return model.SystemSettings{}, nil, err
	}
	if !cfg.TGBotEnabled || cfg.TGBotWriteEpoch != account.epoch {
		return model.SystemSettings{}, nil, sql.ErrNoRows
	}
	var revision int64
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userSelectCols+`, tg_admin_revision FROM users WHERE id = ?`+lock, account.userID), &revision)
	if err != nil {
		return model.SystemSettings{}, nil, err
	}
	if u.Status != "active" || u.TGChatID != account.chatID || revision != account.revision {
		return model.SystemSettings{}, nil, sql.ErrNoRows
	}
	if s.driver == "mysql" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings', 'users') AND ENGINE = 'InnoDB'`).Scan(&n); err != nil {
			return model.SystemSettings{}, nil, err
		}
		if n != 2 {
			return model.SystemSettings{}, nil, sql.ErrNoRows
		}
	}
	return cfg, u, nil
}

func (s *Store) tgWriteOptions() (*sql.TxOptions, string) {
	if s.driver == "mysql" {
		return &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, " FOR UPDATE"
	}
	return nil, ""
}

func (s *Store) withTGAccountWrite(ctx context.Context, account TGAccount, write func(*sql.Tx, string, model.SystemSettings, *model.User) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cfg, u, err := s.lockTGAccount(ctx, tx, lock, account)
	if err != nil {
		return err
	}
	if err := write(tx, lock, cfg, u); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetTGAccountMode(ctx context.Context, account TGAccount, original bool) error {
	return s.withTGAccountWrite(ctx, account, func(tx *sql.Tx, lock string, cfg model.SystemSettings, u *model.User) error {
		if !cfg.AllowsOriginal(u) {
			return sql.ErrNoRows
		}
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT preferences_json FROM users WHERE id = ?`+lock, u.ID).Scan(&raw); err != nil {
			return err
		}
		return mergeUserPreferences(ctx, tx, u.ID, raw, map[string]any{"tg_default_original": original})
	})
}

func (s *Store) SetTGAccountAlbum(ctx context.Context, account TGAccount, albumID int64) (string, error) {
	var name string
	if albumID < 0 {
		return "", sql.ErrNoRows
	}
	err := s.withTGAccountWrite(ctx, account, func(tx *sql.Tx, lock string, _ model.SystemSettings, u *model.User) error {
		if albumID != 0 {
			if err := tx.QueryRowContext(ctx, `SELECT name FROM albums WHERE id = ? AND user_id = ?`+lock, albumID, u.ID).Scan(&name); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET tg_album_id = ? WHERE id = ?`, albumID, u.ID)
		return err
	})
	if err != nil {
		return "", err
	}
	return name, nil
}
