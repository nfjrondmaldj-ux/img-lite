package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

type TGAdminAction string

const (
	TGAdminDisable TGAdminAction = "disable"
	TGAdminRestore TGAdminAction = "restore"
	TGAdminQuota   TGAdminAction = "quota"
)

var ErrTGAdminStale = errors.New("Telegram admin preview is no longer valid")

// TGAdminPreview is an in-process snapshot bound to the current database,
// actor, write policy and target revision. Only the display values are public.
type TGAdminPreview struct {
	actor              TGAdminIdentity
	target             TGAdminUserSummary
	action             TGAdminAction
	quota              int64
	revision           int64
	writeEpoch         string
	oldValue, newValue string
	until              time.Time
}

func (p TGAdminPreview) Target() TGAdminUserSummary { return p.target }
func (p TGAdminPreview) Action() TGAdminAction      { return p.action }
func (p TGAdminPreview) OldValue() string           { return p.oldValue }
func (p TGAdminPreview) NewValue() string           { return p.newValue }
func (p TGAdminPreview) ExpiresAt() time.Time       { return p.until }

func (s *Store) PreviewTGAdminWrite(ctx context.Context, token string, actor TGAdminIdentity, target int64, action TGAdminAction, quotaMiB int64) (TGAdminPreview, error) {
	if target <= 0 || target == actor.UserID ||
		(action == TGAdminQuota && (quotaMiB < 1 || quotaMiB > 1048576)) ||
		(action != TGAdminQuota && quotaMiB != 0) {
		return TGAdminPreview{}, ErrTGAdminStale
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, lock, err := s.beginTGAdminWrite(ctx, actor, false)
	if err != nil {
		return TGAdminPreview{}, err
	}
	defer tx.Rollback()
	writeEpoch, err := validateTGAdminWriter(ctx, tx, lock, token, actor)
	if err != nil {
		return TGAdminPreview{}, err
	}
	u, revision, err := readTGAdminTarget(ctx, tx, lock, target)
	if err != nil {
		return TGAdminPreview{}, err
	}
	p := TGAdminPreview{actor: actor, target: u, action: action, quota: quotaMiB << 20, revision: revision, writeEpoch: writeEpoch}
	switch action {
	case TGAdminDisable:
		if u.Status != "active" {
			return TGAdminPreview{}, ErrTGAdminStale
		}
		p.oldValue, p.newValue = "active", "disabled"
	case TGAdminRestore:
		if u.Status != "disabled" {
			return TGAdminPreview{}, ErrTGAdminStale
		}
		p.oldValue, p.newValue = "disabled", "active"
	case TGAdminQuota:
		if p.quota < u.UsedBytes || p.quota == u.QuotaBytes {
			return TGAdminPreview{}, ErrTGAdminStale
		}
		p.oldValue, p.newValue = strconv.FormatInt(u.QuotaBytes, 10), strconv.FormatInt(p.quota, 10)
	default:
		return TGAdminPreview{}, ErrTGAdminStale
	}
	p.until = time.Now().Add(time.Minute)
	return p, nil
}

func (s *Store) ApplyTGAdminWrite(ctx context.Context, token string, actor TGAdminIdentity, p TGAdminPreview) error {
	if p.actor != actor || p.target.ID <= 0 || p.target.ID == actor.UserID || !time.Now().Before(p.until) {
		return ErrTGAdminStale
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, lock, err := s.beginTGAdminWrite(ctx, actor, true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	writeEpoch, err := validateTGAdminWriter(ctx, tx, lock, token, actor)
	if err != nil {
		return err
	}
	if writeEpoch != p.writeEpoch {
		return ErrTGAdminStale
	}
	target, revision, err := readTGAdminTarget(ctx, tx, lock, p.target.ID)
	if err != nil {
		return err
	}
	if s.driver == "mysql" {
		if err := requireTGAdminInnoDB(ctx, tx); err != nil {
			return err
		}
	}
	now := time.Now() // Check again after waiting on all locks.
	if !now.Before(p.until) || revision != p.revision || target.Status != p.target.Status || target.QuotaBytes != p.target.QuotaBytes {
		return ErrTGAdminStale
	}
	var result sql.Result
	switch p.action {
	case TGAdminDisable, TGAdminRestore:
		result, err = tx.ExecContext(ctx, `UPDATE users SET status = ?, tg_admin_revision = tg_admin_revision + 1, tg_target_revision = tg_target_revision + 1 WHERE id = ?`, p.newValue, target.ID)
	case TGAdminQuota:
		if p.quota < target.UsedBytes {
			return ErrTGAdminStale
		}
		result, err = tx.ExecContext(ctx, `UPDATE users SET quota_bytes = ?, tg_target_revision = tg_target_revision + 1 WHERE id = ?`, p.quota, target.ID)
	default:
		return ErrTGAdminStale
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrTGAdminStale
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tg_admin_audit (actor_id,target_id,action,old_value,new_value,result,created_at) VALUES (?,?,?,?,?,'applied',?)`, actor.UserID, target.ID, p.action, p.oldValue, p.newValue, now.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func requireTGAdminInnoDB(ctx context.Context, tx *sql.Tx) error {
	// Pin the audit table's metadata, like the two tables already read in
	// this transaction, before checking that all three support rollback.
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tg_admin_audit WHERE id = 0`).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings','users','tg_admin_audit') AND ENGINE = 'InnoDB'`).Scan(&n); err != nil {
		return err
	}
	if n != 3 {
		return ErrTGAdminStale
	}
	return nil
}

// Call only while holding the Store read lock, through commit/rollback. SQLite
// takes the writer lock before establishing the confirmation snapshot. InnoDB
// locks the settings row and current chat range (including insertion gaps),
// then the target row. A deadlock/timeout aborts the request without retrying.
func (s *Store) beginTGAdminWrite(ctx context.Context, actor TGAdminIdentity, apply bool) (*sql.Tx, string, error) {
	if actor.UserID <= 0 || actor.ChatID <= 0 || actor.conn == nil || actor.conn != s.db {
		return nil, "", ErrTGAdminStale
	}
	var opts *sql.TxOptions
	lock := ""
	switch s.driver {
	case "mysql":
		if apply {
			opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
			lock = " FOR UPDATE"
		} else {
			opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
		}
	case "sqlite":
	default:
		return nil, "", ErrTGAdminStale
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, "", err
	}
	if apply && s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			tx.Rollback()
			return nil, "", err
		}
	}
	return tx, lock, nil
}

func validateTGAdminWriter(ctx context.Context, tx *sql.Tx, lock, token string, actor TGAdminIdentity) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`+lock).Scan(&raw)
	if err != nil {
		return "", err
	}
	var cfg struct {
		BotEnabled   bool   `json:"tg_bot_enabled"`
		BotToken     string `json:"tg_bot_token"`
		AdminEnabled bool   `json:"tg_admin_enabled"`
		AdminEpoch   string `json:"tg_admin_epoch"`
		WriteEnabled bool   `json:"tg_admin_write_enabled"`
		WriteEpoch   string `json:"tg_admin_write_epoch"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return "", err
	}
	if !cfg.BotEnabled || !cfg.AdminEnabled || !cfg.WriteEnabled || token == "" || strings.TrimSpace(cfg.BotToken) != token ||
		cfg.AdminEpoch == "" || cfg.AdminEpoch != actor.Epoch || cfg.WriteEpoch == "" {
		return "", ErrTGAdminStale
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, tg_admin_revision, role, status FROM users WHERE tg_chat_id = ?`+lock, actor.ChatID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", err
		}
		return "", ErrTGAdminStale
	}
	var userID, revision int64
	var role, status string
	if err := rows.Scan(&userID, &revision, &role, &status); err != nil {
		return "", err
	}
	if userID != actor.UserID || revision != actor.Revision || role != "admin" || status != "active" || rows.Next() {
		return "", ErrTGAdminStale
	}
	return cfg.WriteEpoch, rows.Err()
}

func readTGAdminTarget(ctx context.Context, tx *sql.Tx, lock string, targetID int64) (u TGAdminUserSummary, revision int64, err error) {
	var role string
	err = tx.QueryRowContext(ctx, `SELECT id, username, status, used_bytes, quota_bytes, role, tg_target_revision FROM users WHERE id = ?`+lock, targetID).
		Scan(&u.ID, &u.Username, &u.Status, &u.UsedBytes, &u.QuotaBytes, &role, &revision)
	if err == nil && (role != "user" || (u.Status != "active" && u.Status != "disabled")) {
		err = ErrTGAdminStale
	}
	return
}
