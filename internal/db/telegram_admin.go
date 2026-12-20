package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"img-lite/internal/model"
)

// TGAdminIdentity is a live authorization snapshot, not an authorization grant.
// The connection identity invalidates proofs if the Store switches databases.
type TGAdminIdentity struct {
	UserID   int64
	ChatID   int64
	Revision int64
	Epoch    string
	conn     *sql.DB
}

// ReadTGAdminIdentity reads policy and identity in the same statement. A
// missing or ambiguous ordinary chat binding can never enroll as an admin.
func (s *Store) ReadTGAdminIdentity(ctx context.Context, token string, chatID int64) (TGAdminIdentity, error) {
	if chatID <= 0 || token == "" {
		return TGAdminIdentity{}, sql.ErrNoRows
	}
	conn := s.DB()
	id := TGAdminIdentity{ChatID: chatID, conn: conn}
	var raw, role, status string
	err := conn.QueryRowContext(ctx, `SELECT u.id, u.tg_admin_revision, u.role, u.status, cfg.v
		FROM users u CROSS JOIN settings cfg
		WHERE cfg.k = 'system' AND u.tg_chat_id = ?
		AND NOT EXISTS (SELECT 1 FROM users other WHERE other.tg_chat_id = u.tg_chat_id AND other.id <> u.id)`, chatID).
		Scan(&id.UserID, &id.Revision, &role, &status, &raw)
	if err != nil {
		return TGAdminIdentity{}, err
	}
	var cfg model.SystemSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return TGAdminIdentity{}, err
	}
	if role != "admin" || status != "active" || !cfg.TGBotEnabled || !cfg.TGAdminEnabled || cfg.TGAdminEpoch == "" || strings.TrimSpace(cfg.TGBotToken) != token {
		return TGAdminIdentity{}, sql.ErrNoRows
	}
	id.Epoch = cfg.TGAdminEpoch
	return id, nil
}

// verifyTGBotBinding locks settings, then users, so a saved disable/rotation
// or account change is ordered before or after the complete operation.
func verifyTGBotBinding(ctx context.Context, tx *sql.Tx, driver, lock, token string, proof TGBindProof) error {
	if driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`+lock).Scan(&raw); err != nil {
		return err
	}
	var cfg model.SystemSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return err
	}
	if token == "" || !cfg.TGBotEnabled || strings.TrimSpace(cfg.TGBotToken) != token || cfg.TGBotWriteEpoch != proof.epoch {
		return sql.ErrNoRows
	}
	var status string
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT status, tg_admin_revision FROM users WHERE id = ?`+lock, proof.userID).Scan(&status, &revision); err != nil {
		return err
	}
	if status != "active" || revision != proof.revision {
		return sql.ErrNoRows
	}
	if driver == "mysql" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings', 'users') AND ENGINE = 'InnoDB'`).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			return sql.ErrNoRows
		}
	}
	return nil
}

// TGAdminStorage reports recorded image bytes classified by current strategy,
// not physical disk consumption, thumbnails, or remote usage.
type TGAdminStorage struct {
	Users, Images, Total, Local, External, Unknown int64
}

func (id TGAdminIdentity) ReadOverview(ctx context.Context) (out TGAdminStorage, err error) {
	if id.conn == nil {
		return out, sql.ErrNoRows
	}
	err = id.conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM users), COUNT(*),
		COALESCE(SUM(i.size_bytes),0),
		COALESCE(SUM(CASE WHEN s.driver = 'local' THEN i.size_bytes ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN s.driver IN ('s3','sftp','webdav') THEN i.size_bytes ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN s.driver IS NULL OR s.driver NOT IN ('local','s3','sftp','webdav') THEN i.size_bytes ELSE 0 END),0)
		FROM images i LEFT JOIN strategies s ON s.id = i.strategy_id`).
		Scan(&out.Users, &out.Images, &out.Total, &out.Local, &out.External, &out.Unknown)
	return
}

func (id TGAdminIdentity) ReadDaily(ctx context.Context, start, end int64) (users, images int64, err error) {
	if id.conn == nil {
		return 0, 0, sql.ErrNoRows
	}
	err = id.conn.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM users WHERE created_at >= ? AND created_at < ?),
		(SELECT COUNT(*) FROM images WHERE created_at >= ? AND created_at < ?)`, start, end, start, end).Scan(&users, &images)
	return
}

// TGAdminUserSummary is a deliberate allowlist, not a serialized account.
type TGAdminUserSummary struct {
	ID         int64
	Username   string
	Status     string
	UsedBytes  int64
	QuotaBytes int64
}

func (id TGAdminIdentity) ReadUserSummary(ctx context.Context, userID int64, username string) (out TGAdminUserSummary, err error) {
	if id.conn == nil {
		return out, sql.ErrNoRows
	}
	const query = `SELECT id, username, status, used_bytes, quota_bytes FROM users WHERE `
	var row *sql.Row
	if userID > 0 {
		row = id.conn.QueryRowContext(ctx, query+`id = ?`, userID)
	} else {
		row = id.conn.QueryRowContext(ctx, query+`username = ?`, username)
	}
	err = row.Scan(&out.ID, &out.Username, &out.Status, &out.UsedBytes, &out.QuotaBytes)
	// MySQL collations can match strings that are not byte-for-byte equal.
	if err == nil && userID <= 0 && out.Username != username {
		err = sql.ErrNoRows
	}
	if err != nil {
		return TGAdminUserSummary{}, err
	}
	return
}
