package db

import (
	"context"
	"database/sql"

	"img-lite/internal/model"
)

// lockedTGImage reads only data needed by the mutation and post-commit
// cleanup. Ordinary Bot buttons manage only the binding owner's uploads.
func (s *Store) lockedTGImage(ctx context.Context, tx *sql.Tx, lock string, uid int64, key string) (model.Image, error) {
	var img model.Image
	err := tx.QueryRowContext(ctx, `SELECT id, img_key, user_id, stored_path, strategy_id, size_bytes, visibility FROM images
  WHERE img_key = ? AND user_id = ?`+lock, key, uid).Scan(&img.ID, &img.Key, &img.UserID, &img.StoredPath, &img.StrategyID, &img.SizeBytes, &img.Visibility)
	if err != nil {
		return img, err
	}
	return img, s.requireTGImagesInnoDB(ctx, tx)
}

// Call after referring to images in this transaction, which holds the table's
// metadata lock in MySQL and prevents a concurrent engine change.
func (s *Store) requireTGImagesInnoDB(ctx context.Context, tx *sql.Tx) error {
	if s.driver != "mysql" {
		return nil
	}
	var engine string
	if err := tx.QueryRowContext(ctx, `SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'images'`).Scan(&engine); err != nil {
		return err
	}
	if engine != "InnoDB" {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) ToggleTGImage(ctx context.Context, account TGAccount, key string) (model.Image, error) {
	var img model.Image
	err := s.withTGAccountWrite(ctx, account, func(tx *sql.Tx, lock string, _ model.SystemSettings, u *model.User) error {
		current, err := s.lockedTGImage(ctx, tx, lock, u.ID, key)
		if err != nil {
			return err
		}
		next := "private"
		if current.Visibility == "private" {
			next = "public"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE images SET visibility = ? WHERE id = ? AND user_id = ?`, next, current.ID, u.ID); err != nil {
			return err
		}
		current.Visibility = next
		img = current
		return nil
	})
	if err != nil {
		return model.Image{}, err
	}
	return img, nil
}

func (s *Store) DeleteTGImage(ctx context.Context, account TGAccount, key string) (model.Image, error) {
	var img model.Image
	err := s.withTGAccountWrite(ctx, account, func(tx *sql.Tx, lock string, _ model.SystemSettings, u *model.User) error {
		current, err := s.lockedTGImage(ctx, tx, lock, u.ID, key)
		if err != nil {
			return err
		}
		if err := deleteImageAndRefund(ctx, tx, current); err != nil {
			return err
		}
		img = current
		return nil
	})
	if err != nil {
		return model.Image{}, err
	}
	return img, nil
}
