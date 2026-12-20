package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"
)

// ExportBackupMetadata streams one consistent metadata view. In SQLite mode it
// also creates and checks a database snapshot in the caller's private directory.
// The MySQL result is metadata only, never a restorable database dump.
func (s *Store) ExportBackupMetadata(ctx context.Context, snapshotPath string, w io.Writer) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	driver := s.driver
	conn := s.db
	if driver == "sqlite" {
		if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, snapshotPath); err != nil {
			return "", err
		}
		uri := url.URL{Scheme: "file", Path: snapshotPath, RawQuery: "mode=ro&immutable=1"}
		snapshot, err := sql.Open("sqlite", uri.String())
		if err != nil {
			return "", err
		}
		defer snapshot.Close()
		var result string
		if err := snapshot.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result); err != nil {
			return "", err
		}
		if result != "ok" {
			return "", errors.New("SQLite snapshot failed integrity check")
		}
		conn = snapshot
	}
	opts := &sql.TxOptions{ReadOnly: true}
	if driver == "mysql" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := writeBackupMetadata(ctx, tx, driver, w); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return driver, nil
}

func writeBackupMetadata(ctx context.Context, tx *sql.Tx, driver string, w io.Writer) error {
	var snap SettingsSnapshot
	err := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`).Scan(&snap.raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	snap.exists = err == nil
	cfg, err := decodeSettings(snap)
	if err != nil {
		return err
	}
	cfg.AIModAPIKey, cfg.TurnstileSecretKey, cfg.SMTPPass, cfg.TGBotToken = "", "", "", ""
	cfg.TGBotWriteEpoch, cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = "", "", ""
	var imageCount int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM images`).Scan(&imageCount); err != nil {
		return err
	}
	header, err := json.Marshal(map[string]any{
		"exported_at": time.Now().UTC().Format(time.RFC3339), "driver": driver,
		"settings": cfg, "image_count": imageCount, "metadata_only": true,
	})
	if err != nil {
		return err
	}
	if _, err := w.Write(header[:len(header)-1]); err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	if err := writeBackupRows(ctx, tx, w, enc, `,"users":[`, `SELECT `+userSelectCols+` FROM users ORDER BY id`, func(rows *sql.Rows) (any, error) {
		return scanUser(rows)
	}); err != nil {
		return err
	}
	if err := writeBackupRows(ctx, tx, w, enc, `,"strategies":[`, `SELECT id, name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at FROM strategies ORDER BY id`, func(rows *sql.Rows) (any, error) {
		st, err := scanStrategy(rows)
		if err != nil {
			return nil, err
		}
		st.Config.AccessKey, st.Config.SecretKey = "", ""
		st.Config.SFTPPassword, st.Config.SFTPPrivateKey, st.Config.SFTPPassphrase = "", "", ""
		st.Config.WebDAVPassword = ""
		return st, nil
	}); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `,"images":[`); err != nil {
		return err
	}
	var lastID, written int64
	const pageSize = 200
	for written < imageCount {
		n, err := func() (int, error) {
			rows, err := tx.QueryContext(ctx, imageSelectBase+` WHERE i.id > ? ORDER BY i.id LIMIT ?`, lastID, pageSize)
			if err != nil {
				return 0, err
			}
			defer rows.Close()
			n := 0
			for rows.Next() {
				img, err := scanImage(rows)
				if err != nil {
					return 0, err
				}
				if img.ID <= lastID {
					return 0, errors.New("backup page did not advance")
				}
				if err := writeBackupItem(w, enc, img, written > 0); err != nil {
					return 0, err
				}
				lastID, written = img.ID, written+1
				n++
			}
			return n, rows.Err()
		}()
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
	}
	if written != imageCount {
		return fmt.Errorf("backup image count mismatch: %d of %d", written, imageCount)
	}
	_, err = io.WriteString(w, "]}\n")
	return err
}

func writeBackupRows(ctx context.Context, tx *sql.Tx, w io.Writer, enc *json.Encoder, start, query string, scan func(*sql.Rows) (any, error)) error {
	if _, err := io.WriteString(w, start); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	comma := false
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return err
		}
		if err := writeBackupItem(w, enc, item, comma); err != nil {
			return err
		}
		comma = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = io.WriteString(w, "]")
	return err
}

func writeBackupItem(w io.Writer, enc *json.Encoder, item any, comma bool) error {
	if comma {
		if _, err := io.WriteString(w, ","); err != nil {
			return err
		}
	}
	return enc.Encode(item)
}
