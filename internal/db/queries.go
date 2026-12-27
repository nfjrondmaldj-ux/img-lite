package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"img-lite/internal/model"
)

func RandomSlug(n int) string {
	const alphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

const userSelectCols = `id, username, email, password_hash, role, quota_bytes, used_bytes, default_strategy_id, allow_original, tg_chat_id, tg_username, tg_album_id, status, preferences_json, created_at`

func scanUser(scanner interface{ Scan(dest ...any) error }, extra ...any) (*model.User, error) {
	var u model.User
	var prefRaw string
	var allowOrig int
	err := scanner.Scan(append([]any{
		&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Role,
		&u.QuotaBytes, &u.UsedBytes, &u.DefaultStrategyID, &allowOrig,
		&u.TGChatID, &u.TGUsername, &u.TGAlbumID,
		&u.Status, &prefRaw, &u.CreatedAt,
	}, extra...)...)
	if err != nil {
		return nil, err
	}
	u.AllowOriginal = allowOrig == 1 || u.Role == "admin"
	u.Preferences = model.UserPreferences{
		DefaultFormat: "markdown",
		AutoCopy:      true,
		Theme:         "system",
	}
	if prefRaw != "" {
		_ = json.Unmarshal([]byte(prefRaw), &u.Preferences)
	}
	if u.Preferences.DefaultFormat == "" {
		u.Preferences.DefaultFormat = "markdown"
	}
	return &u, nil
}

func (s *Store) GetUserByID(id int64) (*model.User, error) {
	return getUserByID(s.DB(), id)
}

func getUserByID(conn *sql.DB, id int64) (*model.User, error) {
	row := conn.QueryRow(`SELECT `+userSelectCols+` FROM users WHERE id = ?`, id)
	u, err := scanUser(row)
	if err != nil {
		return nil, err
	}
	_ = conn.QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = ?`, u.ID).Scan(&u.ImageCount)
	return u, nil
}

func (s *Store) GetUserByLogin(login string) (*model.User, error) {
	login = strings.TrimSpace(login)
	row := s.DB().QueryRow(`SELECT `+userSelectCols+` FROM users WHERE username = ? OR email = ? LIMIT 1`, login, login)
	return scanUser(row)
}

func (s *Store) GetUserByTGChatID(chatID int64) (*model.User, error) {
	if chatID == 0 {
		return nil, sql.ErrNoRows
	}
	row := s.DB().QueryRow(`SELECT `+userSelectCols+` FROM users WHERE tg_chat_id = ? LIMIT 1`, chatID)
	u, err := scanUser(row)
	if err != nil {
		return nil, err
	}
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = ?`, u.ID).Scan(&u.ImageCount)
	return u, nil
}

func (s *Store) BindUserTelegram(userID, chatID int64, tgUsername string) error {
	return s.bindUserTelegram(context.Background(), "", nil, userID, chatID, tgUsername)
}

func (s *Store) BindUserTelegramFromBot(ctx context.Context, token string, proof TGBindProof, chatID int64, tgUsername string) error {
	if token == "" || chatID <= 0 {
		return sql.ErrNoRows
	}
	return s.bindUserTelegram(ctx, token, &proof, proof.userID, chatID, tgUsername)
}

func (s *Store) bindUserTelegram(ctx context.Context, token string, proof *TGBindProof, userID, chatID int64, tgUsername string) error {
	if chatID == 0 {
		return sql.ErrNoRows
	}
	// Keep the selected database active through the whole binding mutation.
	// Migration must copy either all of it, or run before it on the new DB.
	s.mu.RLock()
	defer s.mu.RUnlock()
	var opts *sql.TxOptions
	lock := ""
	if proof != nil {
		if proof.conn == nil || proof.conn != s.db {
			return sql.ErrNoRows
		}
		opts, lock = s.tgWriteOptions()
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if proof != nil {
		if err := verifyTGBotBinding(ctx, tx, s.driver, lock, token, *proof); err != nil {
			return err
		}
	}
	// A rebind (even to the same chat) must invalidate previous admin proofs.
	if _, err := tx.ExecContext(ctx, `UPDATE users SET tg_chat_id = 0, tg_username = '', tg_admin_revision = tg_admin_revision + 1 WHERE tg_chat_id = ? AND id <> ?`, chatID, userID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE users SET tg_chat_id = ?, tg_username = ?, tg_admin_revision = tg_admin_revision + 1 WHERE id = ? AND status = 'active'`, chatID, strings.TrimPrefix(strings.TrimSpace(tgUsername), "@"), userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (s *Store) UnbindUserTelegram(userID int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.db.Exec(`UPDATE users SET tg_chat_id = 0, tg_username = '', tg_album_id = 0, tg_admin_revision = tg_admin_revision + 1 WHERE id = ?`, userID)
	return err
}

func (s *Store) CreateUser(username, email, passwordHash, role string, quotaBytes int64, allowOriginal bool) (*model.User, error) {
	pref := model.UserPreferences{DefaultFormat: "markdown", AutoCopy: true, Theme: "system"}
	prefRaw, _ := json.Marshal(pref)
	now := time.Now().Unix()
	allowOrigInt := 0
	if allowOriginal {
		allowOrigInt = 1
	}
	// Keep the insertion and readback on the same database during migration.
	s.mu.RLock()
	defer s.mu.RUnlock()
	res, err := s.db.Exec(
		`INSERT INTO users (username, email, password_hash, role, quota_bytes, used_bytes, default_strategy_id, allow_original, tg_chat_id, tg_username, tg_album_id, status, preferences_json, created_at)
		 VALUES (?, ?, ?, ?, ?, 0, 0, ?, 0, '', 0, 'active', ?, ?)`,
		strings.TrimSpace(username), strings.TrimSpace(strings.ToLower(email)), passwordHash, role, quotaBytes, allowOrigInt, string(prefRaw), now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return getUserByID(s.db, id)
}

func (s *Store) ListUsers() ([]model.User, error) {
	users, err := s.ListAdminUsers()
	var list []model.User
	for _, u := range users {
		list = append(list, u.User)
	}
	return list, err
}

type AdminUser struct {
	model.User
	Revision int64 `json:"revision,string"`
	// AllowOriginal includes the admin role. The editor needs the stored
	// grant separately when changing an administrator back to a user.
	OriginalGranted bool `json:"original_granted"`
}

func (s *Store) ListAdminUsers() ([]AdminUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT ` + userSelectCols + `, tg_target_revision, allow_original FROM users ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []AdminUser
	for rows.Next() {
		var revision int64
		var grant int
		u, err := scanUser(rows, &revision, &grant)
		if err != nil {
			return nil, err
		}
		list = append(list, AdminUser{User: *u, Revision: revision, OriginalGranted: grant == 1})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = ?`, list[i].ID).Scan(&list[i].ImageCount)
	}
	return list, nil
}

var ErrAdminUserConflict = errors.New("admin user revision conflict")

type AdminUserChanges struct {
	Role, Status  *string
	QuotaBytes    *int64
	AllowOriginal *bool
	PasswordHash  string
}

// UpdateAdminUser applies only explicitly requested changes. The same row
// revision is advanced by Telegram writes, so neither interface can replace
// changes committed since the other read the target.
func (s *Store) UpdateAdminUser(ctx context.Context, actorID, userID, revision int64, changes AdminUserChanges) error {
	if actorID <= 0 {
		return ErrSettingsAdminRequired
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize account changes with settings and Telegram mutations before
	// locking actor or target rows. In SQLite take the writer lock first.
	if s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	} else if s.driver == "mysql" {
		var key string
		if err := tx.QueryRowContext(ctx, `SELECT k FROM settings WHERE k = 'system'`+lock).Scan(&key); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else {
		return errors.New("unsupported account transaction driver")
	}
	if err := requireActiveAdmin(ctx, tx, lock, actorID); err != nil {
		return err
	}
	if s.driver == "mysql" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings', 'users') AND ENGINE = 'InnoDB'`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			return errors.New("account transaction requires InnoDB tables")
		}
	}
	if err := updateAdminUser(ctx, tx, userID, revision, changes); err != nil {
		return err
	}
	return tx.Commit()
}

func updateAdminUser(ctx context.Context, conn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, userID, revision int64, changes AdminUserChanges) error {
	assignments := []string{`tg_target_revision = tg_target_revision + 1`}
	var args []any
	if changes.PasswordHash != "" {
		assignments = append(assignments, `tg_admin_revision = tg_admin_revision + 1`, `password_hash = ?`)
		args = append(args, changes.PasswordHash)
	} else if changes.Role != nil || changes.Status != nil {
		// MySQL reads earlier assignments when it evaluates later SET clauses.
		assignments = append(assignments, `tg_admin_revision = tg_admin_revision + CASE WHEN role <> COALESCE(?, role) OR status <> COALESCE(?, status) THEN 1 ELSE 0 END`)
		args = append(args, changes.Role, changes.Status)
	}
	if changes.AllowOriginal != nil {
		assignments = append(assignments, `allow_original = CASE WHEN COALESCE(?, role) = 'admin' THEN 1 ELSE ? END`)
		args = append(args, changes.Role, *changes.AllowOriginal)
	}
	if changes.Role != nil {
		assignments = append(assignments, `role = ?`)
		args = append(args, *changes.Role)
	}
	if changes.Status != nil {
		assignments = append(assignments, `status = ?`)
		args = append(args, *changes.Status)
	}
	if changes.QuotaBytes != nil {
		assignments = append(assignments, `quota_bytes = ?`)
		args = append(args, *changes.QuotaBytes)
	}
	if len(assignments) == 1 {
		return errors.New("no account changes")
	}
	args = append(args, userID, revision)
	res, err := conn.ExecContext(ctx, `UPDATE users SET `+strings.Join(assignments, ", ")+` WHERE id = ? AND tg_target_revision = ?`, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrAdminUserConflict
	}
	return nil
}

func (s *Store) UpdateUserPreferences(ctx context.Context, userID int64, patch map[string]any, defaultStrategyID *int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	}
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT preferences_json FROM users WHERE id = ? AND status = 'active'`+lock, userID).Scan(&raw); err != nil {
		return err
	}
	if len(patch) != 0 {
		if err := mergeUserPreferences(ctx, tx, userID, raw, patch); err != nil {
			return err
		}
	}
	if defaultStrategyID != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET default_strategy_id = ? WHERE id = ?`, *defaultStrategyID, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// The caller holds the user-row lock (or SQLite writer lock) from reading raw
// until commit. Preserve keys unknown to either interface.
func mergeUserPreferences(ctx context.Context, tx *sql.Tx, userID int64, raw string, patch map[string]any) error {
	prefs := map[string]json.RawMessage{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &prefs); err != nil {
			return err
		}
	}
	if prefs == nil {
		prefs = map[string]json.RawMessage{}
	}
	for key, value := range patch {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		prefs[key] = data
	}
	updated, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE users SET preferences_json = ? WHERE id = ?`, string(updated), userID)
	return err
}

func (s *Store) UpdateUserPassword(userID int64, newHash string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.db.Exec(`UPDATE users SET password_hash = ?, tg_admin_revision = tg_admin_revision + 1, tg_target_revision = tg_target_revision + 1 WHERE id = ?`, newHash, userID)
	return err
}

func (s *Store) AdminUpdateUser(userID int64, role, status string, quotaBytes int64, allowOriginal bool, newPassHash string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var revision int64
	if err := s.db.QueryRow(`SELECT tg_target_revision FROM users WHERE id = ?`, userID).Scan(&revision); err != nil {
		return err
	}
	return updateAdminUser(context.Background(), s.db, userID, revision, AdminUserChanges{
		Role: &role, Status: &status, QuotaBytes: &quotaBytes, AllowOriginal: &allowOriginal, PasswordHash: newPassHash,
	})
}

func (s *Store) DeleteUser(userID int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.db.Exec(`DELETE FROM api_tokens WHERE user_id = ?`, userID)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM album_shares WHERE user_id = ?`, userID)
	_, err = s.db.Exec(`DELETE FROM albums WHERE user_id = ?`, userID)
	_, err = s.db.Exec(`DELETE FROM users WHERE id = ?`, userID)
	return err
}

func (s *Store) AdjustUserUsedBytes(userID int64, delta int64) {
	if userID <= 0 {
		return
	}
	_, _ = s.DB().Exec(`UPDATE users SET used_bytes = CASE WHEN used_bytes + ? < 0 THEN 0 ELSE used_bytes + ? END WHERE id = ?`, delta, delta, userID)
}

// Invites
func (s *Store) CreateInvite(quotaBytes int64, maxUses int, expiresAt int64, createdBy int64) (*model.InviteCode, error) {
	code := "INV-" + strings.ToUpper(RandomSlug(10))
	now := time.Now().Unix()
	if maxUses <= 0 {
		maxUses = 1
	}
	res, err := s.DB().Exec(
		`INSERT INTO invite_codes (code, quota_bytes, max_uses, used_count, expires_at, created_by, created_at) VALUES (?, ?, ?, 0, ?, ?, ?)`,
		code, quotaBytes, maxUses, expiresAt, createdBy, now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &model.InviteCode{
		ID: id, Code: code, QuotaBytes: quotaBytes, MaxUses: maxUses, UsedCount: 0, ExpiresAt: expiresAt, CreatedBy: createdBy, CreatedAt: now,
	}, nil
}

func (s *Store) ListInvites() ([]model.InviteCode, error) {
	rows, err := s.DB().Query(`SELECT id, code, quota_bytes, max_uses, used_count, expires_at, created_by, created_at FROM invite_codes ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.InviteCode{}
	for rows.Next() {
		var ic model.InviteCode
		if err := rows.Scan(&ic.ID, &ic.Code, &ic.QuotaBytes, &ic.MaxUses, &ic.UsedCount, &ic.ExpiresAt, &ic.CreatedBy, &ic.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ic)
	}
	return out, nil
}

func (s *Store) ConsumeInvite(code string) (int64, error) {
	code = strings.TrimSpace(code)
	var ic model.InviteCode
	err := s.DB().QueryRow(`SELECT id, quota_bytes, max_uses, used_count, expires_at FROM invite_codes WHERE code = ?`, code).
		Scan(&ic.ID, &ic.QuotaBytes, &ic.MaxUses, &ic.UsedCount, &ic.ExpiresAt)
	if err != nil {
		return 0, fmt.Errorf("邀请码无效")
	}
	now := time.Now().Unix()
	if ic.ExpiresAt > 0 && now > ic.ExpiresAt {
		return 0, fmt.Errorf("邀请码已过期")
	}
	if ic.UsedCount >= ic.MaxUses {
		return 0, fmt.Errorf("邀请码使用次数已达上限")
	}
	res, err := s.DB().Exec(`UPDATE invite_codes SET used_count = used_count + 1 WHERE id = ? AND used_count < max_uses`, ic.ID)
	if err != nil {
		return 0, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return 0, fmt.Errorf("邀请码已被用完")
	}
	return ic.QuotaBytes, nil
}

func (s *Store) DeleteInvite(id int64) error {
	_, err := s.DB().Exec(`DELETE FROM invite_codes WHERE id = ?`, id)
	return err
}

// Strategies
func scanStrategy(scanner interface{ Scan(dest ...any) error }) (*model.Strategy, error) {
	var st model.Strategy
	var isDef, admOnly int
	var cfgRaw string
	err := scanner.Scan(&st.ID, &st.Name, &st.Driver, &st.URLMode, &st.CustomDomain, &isDef, &admOnly, &cfgRaw, &st.CreatedAt)
	if err != nil {
		return nil, err
	}
	st.IsDefault = isDef == 1
	st.AdminOnly = admOnly == 1
	if cfgRaw != "" {
		_ = json.Unmarshal([]byte(cfgRaw), &st.Config)
	}
	return &st, nil
}

func (s *Store) ListStrategies(includeAdminOnly bool) ([]model.Strategy, error) {
	q := `SELECT id, name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at FROM strategies`
	if !includeAdminOnly {
		q += ` WHERE admin_only = 0`
	}
	q += ` ORDER BY is_default DESC, id ASC`
	rows, err := s.DB().Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Strategy{}
	for rows.Next() {
		st, err := scanStrategy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, nil
}

func (s *Store) GetStrategy(id int64) (*model.Strategy, error) {
	row := s.DB().QueryRow(`SELECT id, name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at FROM strategies WHERE id = ?`, id)
	return scanStrategy(row)
}

func (s *Store) GetDefaultStrategy(isAdmin bool) (*model.Strategy, error) {
	q := `SELECT id, name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at FROM strategies`
	if !isAdmin {
		q += ` WHERE admin_only = 0`
	}
	q += ` ORDER BY is_default DESC, id ASC LIMIT 1`
	row := s.DB().QueryRow(q)
	return scanStrategy(row)
}

func (s *Store) SaveStrategy(st model.Strategy) (*model.Strategy, error) {
	raw, err := json.Marshal(st.Config)
	if err != nil {
		return nil, err
	}
	isDef := 0
	if st.IsDefault {
		isDef = 1
		_, _ = s.DB().Exec(`UPDATE strategies SET is_default = 0`)
	}
	admOnly := 0
	if st.AdminOnly {
		admOnly = 1
	}
	if st.URLMode == "" {
		st.URLMode = "proxy"
	}
	st.CustomDomain = strings.TrimRight(strings.TrimSpace(st.CustomDomain), "/")

	if st.ID > 0 {
		_, err = s.DB().Exec(
			`UPDATE strategies SET name = ?, driver = ?, url_mode = ?, custom_domain = ?, is_default = ?, admin_only = ?, config_json = ? WHERE id = ?`,
			st.Name, st.Driver, st.URLMode, st.CustomDomain, isDef, admOnly, string(raw), st.ID,
		)
		if err != nil {
			return nil, err
		}
		return s.GetStrategy(st.ID)
	}
	now := time.Now().Unix()
	res, err := s.DB().Exec(
		`INSERT INTO strategies (name, driver, url_mode, custom_domain, is_default, admin_only, config_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		st.Name, st.Driver, st.URLMode, st.CustomDomain, isDef, admOnly, string(raw), now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetStrategy(id)
}

func (s *Store) DeleteStrategy(id int64) error {
	var imgCount int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE strategy_id = ?`, id).Scan(&imgCount); err != nil {
		return err
	}
	if imgCount > 0 {
		return fmt.Errorf("该存储策略下仍有 %d 张图片，请先删除图片后再移除策略", imgCount)
	}
	var total int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM strategies`).Scan(&total)
	if total <= 1 {
		return fmt.Errorf("至少需要保留一个存储策略")
	}
	_, err := s.DB().Exec(`DELETE FROM strategies WHERE id = ?`, id)
	return err
}

// Albums & Shares
func (s *Store) ListAlbums(userID int64) ([]model.Album, error) {
	rows, err := s.DB().Query(`SELECT id, user_id, name, description, cover_key, created_at FROM albums WHERE user_id = ? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Album{}
	for rows.Next() {
		var a model.Album
		if err := rows.Scan(&a.ID, &a.UserID, &a.Name, &a.Description, &a.CoverKey, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		_ = s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE album_id = ?`, out[i].ID).Scan(&out[i].ImageCount)
		if out[i].CoverKey == "" {
			_ = s.DB().QueryRow(`SELECT img_key FROM images WHERE album_id = ? ORDER BY id DESC LIMIT 1`, out[i].ID).Scan(&out[i].CoverKey)
		}
	}
	return out, nil
}

func (s *Store) GetAlbum(id int64) (*model.Album, error) {
	var a model.Album
	err := s.DB().QueryRow(`SELECT id, user_id, name, description, cover_key, created_at FROM albums WHERE id = ?`, id).
		Scan(&a.ID, &a.UserID, &a.Name, &a.Description, &a.CoverKey, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE album_id = ?`, a.ID).Scan(&a.ImageCount)
	return &a, nil
}

func (s *Store) CreateAlbum(userID int64, name, desc string) (*model.Album, error) {
	now := time.Now().Unix()
	res, err := s.DB().Exec(`INSERT INTO albums (user_id, name, description, cover_key, created_at) VALUES (?, ?, ?, '', ?)`, userID, strings.TrimSpace(name), strings.TrimSpace(desc), now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetAlbum(id)
}

func (s *Store) UpdateAlbum(id, userID int64, name, desc string) error {
	_, err := s.DB().Exec(`UPDATE albums SET name = ?, description = ? WHERE id = ? AND user_id = ?`, strings.TrimSpace(name), strings.TrimSpace(desc), id, userID)
	return err
}

func (s *Store) DeleteAlbum(id, userID int64, isAdmin bool) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ctx := context.Background()
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	}
	var owner int64
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM albums WHERE id = ?`, id).Scan(&owner); err != nil || (!isAdmin && owner != userID) {
		return errors.New("相册不存在或无权删除")
	}
	// TG default-album changes and image inserts lock the user before the
	// album. Deletion uses the same order and rechecks the album under lock.
	var rowID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ?`+lock, owner).Scan(&rowID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE id = ? AND user_id = ?`+lock, id, owner).Scan(&rowID); err != nil {
		return err
	}
	if s.driver == "mysql" {
		for _, query := range []string{`SELECT id FROM images WHERE id = 0`, `SELECT id FROM album_shares WHERE id = 0`} {
			if err := tx.QueryRowContext(ctx, query).Scan(&rowID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()
			AND TABLE_NAME IN ('users', 'albums', 'images', 'album_shares') AND ENGINE = 'InnoDB'`).Scan(&count); err != nil {
			return err
		}
		if count != 4 {
			return errors.New("album deletion requires InnoDB tables")
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE images SET album_id = 0 WHERE album_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM album_shares WHERE album_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET tg_album_id = 0 WHERE id = ? AND tg_album_id = ?`, owner, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM albums WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (s *Store) CreateAlbumShare(albumID, userID int64, passHash string, expiresAt int64) (*model.AlbumShare, error) {
	code := RandomSlug(10)
	now := time.Now().Unix()
	ctx := context.Background()
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, err := s.beginAlbumReferenceWrite(ctx, albumID, userID, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO album_shares (album_id, user_id, code, password_hash, expires_at, views, created_at) VALUES (?, ?, ?, ?, ?, 0, ?)`,
		albumID, userID, code, passHash, expiresAt, now,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &model.AlbumShare{
		ID: id, AlbumID: albumID, UserID: userID, Code: code, HasPassword: passHash != "", ExpiresAt: expiresAt, Views: 0, CreatedAt: now,
	}, nil
}

// The caller holds the Store read lock. These writers acquire only the album
// lock and never request a user row afterwards.
func (s *Store) beginAlbumReferenceWrite(ctx context.Context, albumID, userID int64, isAdmin bool) (*sql.Tx, error) {
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if albumID == 0 {
		return tx, nil
	}
	if s.driver == "sqlite" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	var owner int64
	if err := tx.QueryRowContext(ctx, `SELECT user_id FROM albums WHERE id = ?`+lock, albumID).Scan(&owner); err != nil || (!isAdmin && owner != userID) {
		tx.Rollback()
		return nil, errors.New("相册不存在或无权操作")
	}
	return tx, nil
}

func (s *Store) ListAlbumShares(userID int64) ([]model.AlbumShare, error) {
	rows, err := s.DB().Query(
		`SELECT sh.id, sh.album_id, COALESCE(al.name, ''), sh.user_id, sh.code, sh.password_hash, sh.expires_at, sh.views, sh.created_at
		 FROM album_shares sh LEFT JOIN albums al ON al.id = sh.album_id
		 WHERE sh.user_id = ? ORDER BY sh.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.AlbumShare{}
	for rows.Next() {
		var sh model.AlbumShare
		if err := rows.Scan(&sh.ID, &sh.AlbumID, &sh.AlbumName, &sh.UserID, &sh.Code, &sh.PasswordHash, &sh.ExpiresAt, &sh.Views, &sh.CreatedAt); err != nil {
			return nil, err
		}
		sh.HasPassword = sh.PasswordHash != ""
		out = append(out, sh)
	}
	return out, nil
}

func (s *Store) GetAlbumShareByCode(code string) (*model.AlbumShare, error) {
	var sh model.AlbumShare
	err := s.DB().QueryRow(
		`SELECT sh.id, sh.album_id, COALESCE(al.name, ''), sh.user_id, sh.code, sh.password_hash, sh.expires_at, sh.views, sh.created_at
		 FROM album_shares sh LEFT JOIN albums al ON al.id = sh.album_id
		 WHERE sh.code = ?`, code).
		Scan(&sh.ID, &sh.AlbumID, &sh.AlbumName, &sh.UserID, &sh.Code, &sh.PasswordHash, &sh.ExpiresAt, &sh.Views, &sh.CreatedAt)
	if err != nil {
		return nil, err
	}
	sh.HasPassword = sh.PasswordHash != ""
	return &sh, nil
}

func (s *Store) IncrementShareViews(id int64) {
	_, _ = s.DB().Exec(`UPDATE album_shares SET views = views + 1 WHERE id = ?`, id)
}

func (s *Store) DeleteAlbumShare(id, userID int64, isAdmin bool) error {
	if isAdmin {
		_, err := s.DB().Exec(`DELETE FROM album_shares WHERE id = ?`, id)
		return err
	}
	_, err := s.DB().Exec(`DELETE FROM album_shares WHERE id = ? AND user_id = ?`, id, userID)
	return err
}

// Images
type ImageFilter struct {
	UserID       int64
	Scope        string // "mine", "guest", "all", "user"
	TargetUserID int64
	AlbumID      int64 // 0=all, -1=uncategorized, >0=specific album
	StrategyID   int64
	Visibility   string
	Keyword      string
	Page         int
	PerPage      int
}

func scanImage(scanner interface{ Scan(dest ...any) error }) (*model.Image, error) {
	var img model.Image
	err := scanner.Scan(
		&img.ID, &img.Key, &img.UserID, &img.AlbumID, &img.StrategyID,
		&img.OriginName, &img.StoredPath, &img.MimeType, &img.Extension,
		&img.Width, &img.Height, &img.SizeBytes, &img.OriginSizeBytes,
		&img.MD5, &img.SHA1, &img.Visibility, &img.UploaderIP, &img.CreatedAt,
		&img.AlbumName, &img.StrategyName, &img.Username,
	)
	if err != nil {
		return nil, err
	}
	return &img, nil
}

const imageSelectBase = `
SELECT i.id, i.img_key, i.user_id, i.album_id, i.strategy_id,
       i.origin_name, i.stored_path, i.mime_type, i.extension,
       i.width, i.height, i.size_bytes, i.origin_size_bytes,
       i.md5, i.sha1, i.visibility, i.uploader_ip, i.created_at,
       COALESCE(a.name, ''), COALESCE(st.name, ''), COALESCE(u.username, '游客')
FROM images i
LEFT JOIN albums a ON a.id = i.album_id
LEFT JOIN strategies st ON st.id = i.strategy_id
LEFT JOIN users u ON u.id = i.user_id
`

// ErrImageCommitUnknown means the driver could not confirm the commit.
// Retain the objects for reconciliation rather than deleting a potentially live image.
var ErrImageCommitUnknown = errors.New("无法确认图片是否已保存，请检查图库后再试")
var ErrOriginalPermissionChanged = errors.New("原图上传权限已变化，请重新选择上传方式")

func (s *Store) InsertImage(img *model.Image) error {
	return s.InsertImageContext(context.Background(), img)
}

func (s *Store) InsertImageContext(ctx context.Context, img *model.Image) error {
	return s.insertImage(ctx, img, nil, false, false)
}

func (s *Store) InsertUploadImage(ctx context.Context, img *model.Image, original bool) error {
	return s.insertImage(ctx, img, nil, original, false)
}

func (s *Store) InsertTGImage(ctx context.Context, img *model.Image, account TGAccount, original bool) error {
	return s.insertImage(ctx, img, &account, original, false)
}

var ErrURLFetchChanged = errors.New("转存权限已变化，请刷新后重试")

// InsertFetchedImage revalidates the fetch policy under the same locks as the debit and insert.
func (s *Store) InsertFetchedImage(ctx context.Context, img *model.Image, account *TGAccount, original bool) error {
	return s.insertImage(ctx, img, account, original, true)
}

func (s *Store) insertImage(ctx context.Context, img *model.Image, account *TGAccount, original, fetched bool) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	opts, lock := s.tgWriteOptions()
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if account != nil {
		cfg, u, err := s.lockTGAccount(ctx, tx, lock, *account)
		if err != nil {
			return err
		}
		if img.UserID != u.ID {
			return sql.ErrNoRows
		}
		if fetched && !cfg.AllowsURLFetch(u) {
			return ErrURLFetchChanged
		}
		if original && !cfg.AllowsOriginal(u) {
			return ErrOriginalPermissionChanged
		}
	} else if original || fetched {
		if err := s.lockUploadPermission(ctx, tx, lock, img.UserID, original, fetched); err != nil {
			return err
		}
	}
	if (account != nil || original || fetched) && s.driver == "mysql" {
		// Acquire the table metadata lock before checking the storage engine.
		rows, err := tx.QueryContext(ctx, `SELECT id FROM images WHERE id = 0 FOR UPDATE`)
		if err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := s.requireTGImagesInnoDB(ctx, tx); err != nil {
			return err
		}
	}
	// Charge only the stored bytes, but enforce both original and output limits
	// against the current balance. Roll back the debit if the insert fails.
	if img.UserID > 0 {
		result, err := tx.ExecContext(ctx, `UPDATE users SET used_bytes = used_bytes + ?
			WHERE id = ? AND status = 'active' AND (quota_bytes <= 0 OR quota_bytes - used_bytes >= ?)`,
			img.SizeBytes, img.UserID, max(img.OriginSizeBytes, img.SizeBytes))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("您的存储配额不足或账号不可用")
		}
	}
	if img.AlbumID != 0 {
		if fetched && img.UserID <= 0 {
			return sql.ErrNoRows
		}
		var album int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM albums WHERE id = ? AND user_id = ?`+lock, img.AlbumID, img.UserID).Scan(&album); err != nil {
			return err
		}
		if fetched && s.driver == "mysql" {
			var engine string
			if err := tx.QueryRowContext(ctx, `SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'albums'`).Scan(&engine); err != nil {
				return err
			}
			if engine != "InnoDB" {
				return sql.ErrNoRows
			}
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO images (img_key, user_id, album_id, strategy_id, origin_name, stored_path, mime_type, extension, width, height, size_bytes, origin_size_bytes, md5, sha1, visibility, uploader_ip, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		img.Key, img.UserID, img.AlbumID, img.StrategyID, img.OriginName, img.StoredPath,
		img.MimeType, img.Extension, img.Width, img.Height, img.SizeBytes, img.OriginSizeBytes,
		img.MD5, img.SHA1, img.Visibility, img.UploaderIP, img.CreatedAt,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		if ctx.Err() != nil && (errors.Is(err, sql.ErrTxDone) || errors.Is(err, ctx.Err())) {
			return ctx.Err()
		}
		return ErrImageCommitUnknown
	}
	img.ID = id
	return nil
}

// Take settings before the user row, matching settings and Telegram writes.
// On SQLite acquire the write lock before reading either value.
func (s *Store) lockUploadPermission(ctx context.Context, tx *sql.Tx, lock string, userID int64, original, fetched bool) error {
	if userID < 0 || (userID == 0 && original) {
		return ErrOriginalPermissionChanged
	}
	if lock == "" {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET updated_at = updated_at WHERE k = 'system'`); err != nil {
			return err
		}
	}
	var snap SettingsSnapshot
	readErr := tx.QueryRowContext(ctx, `SELECT v FROM settings WHERE k = 'system'`+lock).Scan(&snap.raw)
	if readErr != nil && !errors.Is(readErr, sql.ErrNoRows) {
		return readErr
	}
	snap.exists = readErr == nil
	cfg, err := decodeSettings(snap)
	if err != nil {
		return err
	}
	if fetched && !snap.exists {
		return ErrURLFetchChanged
	}
	if userID == 0 {
		if !fetched || !cfg.AllowsURLFetch(nil) {
			return ErrURLFetchChanged
		}
	} else {
		var u model.User
		var grant int
		err = tx.QueryRowContext(ctx, `SELECT role, status, allow_original FROM users WHERE id = ?`+lock, userID).Scan(&u.Role, &u.Status, &grant)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOriginalPermissionChanged
		}
		if err != nil {
			return err
		}
		u.AllowOriginal = grant == 1
		if fetched && (u.Status != "active" || !cfg.AllowsURLFetch(&u)) {
			return ErrURLFetchChanged
		}
		if original && (u.Status != "active" || !cfg.AllowsOriginal(&u)) {
			return ErrOriginalPermissionChanged
		}
	}
	if s.driver == "mysql" {
		var engines int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('settings', 'users') AND ENGINE = 'InnoDB'`).Scan(&engines); err != nil {
			return err
		}
		if engines != 2 {
			return ErrOriginalPermissionChanged
		}
	}
	return nil
}

func (s *Store) GetImageByKey(key string) (*model.Image, error) {
	row := s.DB().QueryRow(imageSelectBase+` WHERE i.img_key = ?`, key)
	return scanImage(row)
}

func (s *Store) GetImageByStoredPath(relPath string) (*model.Image, error) {
	row := s.DB().QueryRow(imageSelectBase+` WHERE i.stored_path = ?`, relPath)
	return scanImage(row)
}

func (s *Store) ListImages(f ImageFilter) ([]model.Image, int64, error) {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PerPage <= 0 || f.PerPage > 200 {
		f.PerPage = 40
	}
	where := []string{"1=1"}
	args := []any{}
	switch f.Scope {
	case "all":
		// No user_id filter
	case "guest":
		where = append(where, "i.user_id = 0")
	case "user":
		where = append(where, "i.user_id = ?")
		args = append(args, f.TargetUserID)
	default: // "mine"
		where = append(where, "i.user_id = ?")
		args = append(args, f.UserID)
	}
	if f.AlbumID == -1 {
		where = append(where, "i.album_id = 0")
	} else if f.AlbumID > 0 {
		where = append(where, "i.album_id = ?")
		args = append(args, f.AlbumID)
	}
	if f.StrategyID > 0 {
		where = append(where, "i.strategy_id = ?")
		args = append(args, f.StrategyID)
	}
	if f.Visibility != "" {
		where = append(where, "i.visibility = ?")
		args = append(args, f.Visibility)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		where = append(where, "(i.origin_name LIKE ? OR i.img_key LIKE ? OR i.extension LIKE ? OR i.uploader_ip LIKE ?)")
		like := "%" + kw + "%"
		args = append(args, like, like, like, like)
	}

	whereSQL := " WHERE " + strings.Join(where, " AND ")
	var total int64
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM images i`+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset := (f.Page - 1) * f.PerPage
	qArgs := append(append([]any{}, args...), f.PerPage, offset)
	rows, err := s.DB().Query(imageSelectBase+whereSQL+` ORDER BY i.id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []model.Image{}
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *img)
	}
	return out, total, nil
}

func (s *Store) BatchUpdateImages(keys []string, userID int64, isAdmin bool, setAlbum *int64, setVisibility *string) error {
	if len(keys) == 0 {
		return nil
	}
	ph := make([]string, len(keys))
	args := []any{}
	for i, k := range keys {
		ph[i] = "?"
		args = append(args, k)
	}
	cond := fmt.Sprintf("img_key IN (%s)", strings.Join(ph, ","))
	if !isAdmin {
		cond += " AND user_id = ?"
		args = append(args, userID)
	}

	ctx := context.Background()
	var albumID int64
	if setAlbum != nil {
		albumID = *setAlbum
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	tx, err := s.beginAlbumReferenceWrite(ctx, albumID, userID, isAdmin)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if setAlbum != nil {
		updArgs := append([]any{albumID}, args...)
		if _, err := tx.ExecContext(ctx, `UPDATE images SET album_id = ? WHERE `+cond, updArgs...); err != nil {
			return err
		}
	}
	if setVisibility != nil && (*setVisibility == "public" || *setVisibility == "private") {
		updArgs := append([]any{*setVisibility}, args...)
		if _, err := tx.ExecContext(ctx, `UPDATE images SET visibility = ? WHERE `+cond, updArgs...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ImagesForMutation(keys []string, userID int64, isAdmin bool) ([]model.Image, error) {
	return imagesForMutation(s.DB(), keys, userID, isAdmin)
}

func imagesForMutation(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, keys []string, userID int64, isAdmin bool) ([]model.Image, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ph := make([]string, len(keys))
	args := []any{}
	for i, k := range keys {
		ph[i] = "?"
		args = append(args, k)
	}
	cond := fmt.Sprintf("i.img_key IN (%s)", strings.Join(ph, ","))
	if !isAdmin {
		cond += " AND i.user_id = ?"
		args = append(args, userID)
	}

	rows, err := q.Query(imageSelectBase+" WHERE "+cond+" ORDER BY i.user_id, i.id", args...)
	if err != nil {
		return nil, err
	}
	var targets []model.Image
	for rows.Next() {
		img, err := scanImage(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		targets = append(targets, *img)
	}
	rows.Close()
	return targets, rows.Err()
}

func (s *Store) PopImagesForDelete(keys []string, userID int64, isAdmin bool) ([]model.Image, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	targets, err := imagesForMutation(tx, keys, userID, isAdmin)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	if s.driver == "mysql" {
		// The selection above holds metadata locks for both tables.
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ('users','images') AND ENGINE = 'InnoDB'`).Scan(&n); err != nil {
			return nil, err
		}
		if n != 2 {
			return nil, errors.New("删除图片需要事务支持")
		}
	}
	removed := targets[:0]
	var lockedOwner int64
	for _, img := range targets {
		// Match the Bot's user-before-image lock order, including admin batches.
		if s.driver == "mysql" && img.UserID > 0 && img.UserID != lockedOwner {
			err := tx.QueryRow(`SELECT id FROM users WHERE id = ? FOR UPDATE`, img.UserID).Scan(&lockedOwner)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if err := deleteImageAndRefund(ctx, tx, img); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return nil, err
		}
		removed = append(removed, img)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return removed, nil
}

// Only the transaction that removed this image may refund it or schedule cleanup.
func deleteImageAndRefund(ctx context.Context, tx *sql.Tx, img model.Image) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM images WHERE id = ? AND user_id = ? AND img_key = ? AND size_bytes = ? AND stored_path = ? AND strategy_id = ?`, img.ID, img.UserID, img.Key, img.SizeBytes, img.StoredPath, img.StrategyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	if img.UserID > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE users SET used_bytes = CASE WHEN used_bytes < ? THEN 0 ELSE used_bytes - ? END WHERE id = ?`, img.SizeBytes, img.SizeBytes, img.UserID)
	}
	return err
}

// PopExpiredGuestImages returns and deletes guest images (user_id = 0) older than cutoffUnix.
func (s *Store) PopExpiredGuestImages(cutoffUnix int64) ([]model.Image, error) {
	rows, err := s.DB().Query(imageSelectBase+` WHERE i.user_id = 0 AND i.created_at < ? LIMIT 200`, cutoffUnix)
	if err != nil {
		return nil, err
	}
	var targets []model.Image
	for rows.Next() {
		if img, err := scanImage(rows); err == nil {
			targets = append(targets, *img)
		}
	}
	rows.Close()
	for _, img := range targets {
		_, _ = s.DB().Exec(`DELETE FROM images WHERE id = ?`, img.ID)
	}
	return targets, nil
}

// GuestUploadCountSince returns a nonnegative success count, or -1 on query failure.
func (s *Store) GuestUploadCountSince(ip string, cutoffUnix int64) int {
	var cnt int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = 0 AND uploader_ip = ? AND created_at >= ?`, ip, cutoffUnix).Scan(&cnt); err != nil {
		return -1
	}
	return cnt
}

// GuestImageCount returns total guest images in the database for admin filter badge.
func (s *Store) GuestImageCount() int64 {
	var cnt int64
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM images WHERE user_id = 0`).Scan(&cnt)
	return cnt
}
func (s *Store) CreateAPIToken(userID int64, name string) (string, *model.APIToken, error) {
	if strings.TrimSpace(name) == "" {
		name = "默认客户端 Token"
	}
	rawSecret := RandomSlug(40)
	now := time.Now().Unix()
	tempPrefix := rawSecret[:8]
	tempHash := HashToken(rawSecret)

	res, err := s.DB().Exec(
		`INSERT INTO api_tokens (user_id, name, token_prefix, token_hash, last_used_at, created_at) VALUES (?, ?, ?, ?, 0, ?)`,
		userID, strings.TrimSpace(name), tempPrefix, tempHash, now,
	)
	if err != nil {
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	fullToken := fmt.Sprintf("%d|%s", id, rawSecret)
	finalHash := HashToken(fullToken)
	prefix := fmt.Sprintf("%d|%s...", id, rawSecret[:6])
	_, _ = s.DB().Exec(`UPDATE api_tokens SET token_hash = ?, token_prefix = ? WHERE id = ?`, finalHash, prefix, id)

	return fullToken, &model.APIToken{
		ID: id, UserID: userID, Name: name, TokenPrefix: prefix, LastUsedAt: 0, CreatedAt: now,
	}, nil
}

func (s *Store) AuthAPIToken(rawToken string) (*model.User, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, sql.ErrNoRows
	}
	h := HashToken(rawToken)
	var tokenID, userID int64
	err := s.DB().QueryRow(`SELECT id, user_id FROM api_tokens WHERE token_hash = ?`, h).Scan(&tokenID, &userID)
	if err != nil {
		return nil, err
	}
	_, _ = s.DB().Exec(`UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, time.Now().Unix(), tokenID)
	u, err := s.GetUserByID(userID)
	if err != nil {
		return nil, err
	}
	if u.Status != "active" {
		return nil, fmt.Errorf("账号已停用")
	}
	return u, nil
}

func (s *Store) ListAPITokens(userID int64) ([]model.APIToken, error) {
	rows, err := s.DB().Query(`SELECT id, user_id, name, token_prefix, last_used_at, created_at FROM api_tokens WHERE user_id = ? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.APIToken{}
	for rows.Next() {
		var t model.APIToken
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenPrefix, &t.LastUsedAt, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *Store) DeleteAPIToken(id, userID int64) error {
	_, err := s.DB().Exec(`DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID)
	return err
}

// Dashboard Stats
type StatsSummary struct {
	UserImages      int64  `json:"user_images"`
	UserSizeBytes   int64  `json:"user_size_bytes"`
	UserSavedBytes  int64  `json:"user_saved_bytes"`
	UserQuotaBytes  int64  `json:"user_quota_bytes"`
	UserAlbums      int64  `json:"user_albums"`
	TotalImages     int64  `json:"total_images,omitempty"`
	TotalSizeBytes  int64  `json:"total_size_bytes,omitempty"`
	TotalSavedBytes int64  `json:"total_saved_bytes,omitempty"`
	TotalUsers      int64  `json:"total_users,omitempty"`
	DBDriver        string `json:"db_driver"`
}

func (s *Store) GetStats(u *model.User) StatsSummary {
	st := StatsSummary{
		UserQuotaBytes: u.QuotaBytes,
		DBDriver:       s.Driver(),
	}
	var origSum int64
	_ = s.DB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0), COALESCE(SUM(origin_size_bytes), 0) FROM images WHERE user_id = ?`, u.ID).
		Scan(&st.UserImages, &st.UserSizeBytes, &origSum)
	if origSum > st.UserSizeBytes {
		st.UserSavedBytes = origSum - st.UserSizeBytes
	}
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM albums WHERE user_id = ?`, u.ID).Scan(&st.UserAlbums)

	if u.Role == "admin" {
		var totalOrig int64
		_ = s.DB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0), COALESCE(SUM(origin_size_bytes), 0) FROM images`).
			Scan(&st.TotalImages, &st.TotalSizeBytes, &totalOrig)
		if totalOrig > st.TotalSizeBytes {
			st.TotalSavedBytes = totalOrig - st.TotalSizeBytes
		}
		_ = s.DB().QueryRow(`SELECT COUNT(*) FROM users`).Scan(&st.TotalUsers)
	}
	return st
}
