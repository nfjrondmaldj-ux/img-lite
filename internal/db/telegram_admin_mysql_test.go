package db

import (
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The explicit port/credentials must point to a new, disposable MySQL instance
// on loopback. The test migrates its fixture into that empty test database.
func TestTGAdminWriteMySQLMigration(t *testing.T) {
	portText := os.Getenv("IMG_LITE_TEST_MYSQL_PORT")
	if portText == "" {
		t.Skip("requires an isolated loopback MySQL fixture")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 1024 || port > 65535 || os.Getenv("IMG_LITE_TEST_MYSQL_PASSWORD") == "" {
		t.Fatal("invalid isolated MySQL fixture configuration")
	}
	s, _, id, target := tgWriteFixture(t)
	preview := mustTGAdminPreview(t, s, id, target.ID, TGAdminDisable, 0)
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, preview); err != nil {
		t.Fatal(err)
	}
	oldPreview := mustTGAdminPreview(t, s, id, target.ID, TGAdminRestore, 0)
	oldBinding, err := s.ReadTGBindProof(t.Context(), testTGAdminBot, id.UserID)
	if err != nil {
		t.Fatal(err)
	}
	oldSettings, oldSnapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(database string) (map[string]int, error) {
		return s.MigrateToMySQL("127.0.0.1", port, database, "img_lite_test", os.Getenv("IMG_LITE_TEST_MYSQL_PASSWORD"))
	}
	t.Run("shared SQLite is not cut over", func(t *testing.T) {
		peer, err := NewStore(s.DataDir())
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close()
		if counts, err := migrate("img_lite_test"); err == nil {
			t.Fatalf("cutover accepted while another SQLite Store was open: %v", counts)
		}
		if source, err := LoadOrInitBoot(s.DataDir()); err != nil || source.Driver != "sqlite" || s.Driver() != "sqlite" {
			t.Fatalf("cutover published while the source was shared: driver=%s, err=%v", source.Driver, err)
		}
		if _, err := peer.DB().Exec(`UPDATE users SET allow_original = 1 WHERE id = ?`, target.ID); err != nil {
			t.Fatalf("shared source stopped accepting writes: %v", err)
		}
		dst := s.Boot()
		dst.Driver, dst.MySQLHost, dst.MySQLPort = "mysql", "127.0.0.1", port
		dst.MySQLDB, dst.MySQLUser, dst.MySQLPass = "img_lite_test", "img_lite_test", os.Getenv("IMG_LITE_TEST_MYSQL_PASSWORD")
		destination, err := OpenRaw(dst)
		if err != nil {
			t.Fatal(err)
		}
		defer destination.Close()
		var tables int
		if err := destination.QueryRow(`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()`).Scan(&tables); err != nil || tables != 0 {
			t.Fatalf("refused migration touched the target: tables=%d, err=%v", tables, err)
		}
	})
	if t.Failed() {
		return
	}
	t.Run("failed migration leaves source writable", func(t *testing.T) {
		if _, err := migrate("missing_disposable_database"); err == nil {
			t.Fatal("missing target unexpectedly accepted")
		}
		peer, err := NewStore(s.DataDir())
		if err != nil {
			t.Fatalf("failed migration stranded the source: %v", err)
		}
		defer peer.Close()
		if peer.Driver() != "sqlite" {
			t.Fatal("failed migration published new driver")
		}
		if _, err := peer.DB().Exec(`UPDATE users SET allow_original = 0 WHERE id = ?`, target.ID); err != nil {
			t.Fatalf("source not writable after failed migration: %v", err)
		}
		if u, err := s.GetUserByID(target.ID); err != nil || u.AllowOriginal {
			t.Fatalf("original store cannot see peer write: %v", err)
		}
		if _, err := s.DB().Exec(`UPDATE users SET allow_original = 1 WHERE id = ?`, target.ID); err != nil {
			t.Fatalf("original store could not restore fixture: %v", err)
		}
	})
	if t.Failed() {
		return
	}
	// Also run against a disposable server started with --sql-mode=.
	for _, field := range []string{"stored_path", "username", "origin_name"} {
		t.Run("reject truncation of "+field, func(t *testing.T) {
			var err error
			if field == "username" {
				_, err = s.DB().Exec(`UPDATE users SET username=? WHERE id=?`, strings.Repeat("名", 65), target.ID)
			} else if field == "origin_name" {
				_, err = s.DB().Exec(`INSERT INTO images (img_key,strategy_id,origin_name,stored_path,mime_type,extension,created_at) VALUES ('legacy',1,?,'legacy.png','image/png','png',1)`, strings.Repeat("名", 255)+" ")
			} else {
				_, err = s.DB().Exec(`INSERT INTO images (img_key,strategy_id,origin_name,stored_path,mime_type,extension,created_at) VALUES ('legacy',1,'legacy.png',?,'image/png','png',1)`, strings.Repeat("p", 192))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = migrate("img_lite_test"); err == nil {
				t.Fatalf("published truncated %s", field)
			}
			boot, err := LoadOrInitBoot(s.DataDir())
			if err != nil || boot.Driver != "sqlite" || s.Driver() != "sqlite" {
				t.Fatalf("source not retained: %v", err)
			}
			if field == "username" {
				_, err = s.DB().Exec(`UPDATE users SET username=? WHERE id=?`, target.Username, target.ID)
			} else {
				_, err = s.DB().Exec(`DELETE FROM images WHERE img_key='legacy'`)
			}
			if err != nil {
				t.Fatalf("source not writable after incompatible data: %v", err)
			}
		})
		if t.Failed() {
			return
		}
	}
	// A peer that dropped its idle connection no longer holds a native
	// SQLite lock. It must not reconnect to the old file after cutover.
	dormant, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dormant.Close()
	dormant.DB().SetMaxIdleConns(0)
	if err := dormant.DB().Ping(); err != nil {
		t.Fatal(err)
	}
	retired, err := s.CreateUser("retired", "retired@example.test", "unused", "user", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(retired.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a deleted default album left behind by an older release.
	if _, err := s.DB().Exec(`UPDATE users SET tg_album_id=1 WHERE id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	boundary := strings.Repeat("名", 254) + " "
	if _, err := s.DB().Exec(`INSERT INTO images (img_key,strategy_id,origin_name,stored_path,mime_type,extension,created_at) VALUES ('boundary',1,?,'boundary.png','image/png','png',1)`, boundary); err != nil {
		t.Fatal(err)
	}
	oldDB := s.DB()
	counts, err := migrate("img_lite_test")
	if err != nil || counts["users"] != 2 || counts["tg_admin_audit"] != 1 {
		t.Fatalf("migration counts incorrect: %v; %v", counts, err)
	}
	if u, err := s.GetUserByID(target.ID); err != nil || u.TGAlbumID != 0 {
		t.Fatal("orphaned album survived cutover")
	}
	var copied string
	if err := s.DB().QueryRow(`SELECT origin_name FROM images WHERE img_key='boundary'`).Scan(&copied); err != nil || copied != boundary {
		t.Fatal("boundary filename did not round trip")
	}
	if _, err := oldDB.Exec(`UPDATE users SET allow_original = 1 WHERE id = ?`, target.ID); !errors.Is(err, sql.ErrConnDone) && (err == nil || err.Error() != "sql: database is closed") {
		t.Fatalf("old source connection could still write after cutover: %v", err)
	}
	if _, err := dormant.DB().Exec(`UPDATE users SET allow_original = 0 WHERE id = ?`, target.ID); err == nil {
		t.Fatal("idle peer reopened and changed the old SQLite database after cutover")
	}
	reopened, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.Driver() != "mysql" {
		t.Fatal("startup after cutover reopened the old SQLite database")
	}
	t.Run("retired account ID stays retired", func(t *testing.T) {
		created, err := reopened.CreateUser("after_move", "after_move@example.test", "unused", "user", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		if created.ID <= retired.ID {
			t.Fatalf("new id %d did not exceed deleted id %d", created.ID, retired.ID)
		}
		if _, err := s.GetUserByID(retired.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("retired identity resolves after migration: %v", err)
		}
		var actorID, targetID int64
		if err := s.DB().QueryRow(`SELECT actor_id, target_id FROM tg_admin_audit`).Scan(&actorID, &targetID); err != nil || actorID != id.UserID || targetID != target.ID {
			t.Fatalf("audit attribution changed: %v", err)
		}
	})
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, oldPreview); !errors.Is(err, ErrTGAdminStale) {
		t.Fatalf("old database proof was not rejected: %v", err)
	}
	if err := s.BindUserTelegramFromBot(t.Context(), testTGAdminBot, oldBinding, id.ChatID, "offline"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("binding proof survived database cutover: %v", err)
	}
	if err := s.SaveSettings(t.Context(), oldSnapshot, oldSettings); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("old database settings snapshot was not rejected: %v", err)
	}
	current, err := s.ReadTGAdminIdentity(t.Context(), testTGAdminBot, id.ChatID)
	if err != nil || current.Revision != id.Revision {
		t.Fatalf("actor revision not preserved: %v", err)
	}
	preview = mustTGAdminPreview(t, s, current, target.ID, TGAdminRestore, 0)
	if preview.revision != oldPreview.revision {
		t.Fatal("target revision not preserved")
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { results <- s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, current, preview) })
	}
	wg.Wait()
	close(results)
	var applied int
	for err := range results {
		if err == nil {
			applied++
		} else if !errors.Is(err, ErrTGAdminStale) {
			t.Fatal(err)
		}
	}
	if applied != 1 {
		t.Fatalf("applied %d times", applied)
	}
	assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 2)

	if _, err := s.DB().Exec(`CREATE TRIGGER reject_tg_audit BEFORE INSERT ON tg_admin_audit FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'synthetic audit failure'`); err != nil {
		t.Fatal(err)
	}
	preview = mustTGAdminPreview(t, s, current, target.ID, TGAdminDisable, 0)
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, current, preview); err == nil {
		t.Fatal("account changed without a successful audit")
	}
	assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 2)
	if _, err := s.DB().Exec(`DROP TRIGGER reject_tg_audit`); err != nil {
		t.Fatal(err)
	}

	// A manually modified schema must not be treated as transactional.
	if _, err := s.DB().Exec(`ALTER TABLE tg_admin_audit ENGINE=MyISAM`); err != nil {
		t.Fatal(err)
	}
	preview = mustTGAdminPreview(t, s, current, target.ID, TGAdminDisable, 0)
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, current, preview); !errors.Is(err, ErrTGAdminStale) {
		t.Fatalf("nontransactional schema must reject the write: %v", err)
	}
	assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 2)
	if _, err := s.DB().Exec(`ALTER TABLE tg_admin_audit ENGINE=InnoDB`); err != nil {
		t.Fatal(err)
	}
	t.Run("web and Telegram account revision", func(t *testing.T) {
		u, err := s.CreateUser("web-editor-target", "web-editor-target@example.test", "fixture-hash", "user", 8<<20, true)
		if err != nil {
			t.Fatal(err)
		}
		const chat = 7654321
		if err := s.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
			t.Fatal(err)
		}
		_, before, err := s.ReadTGAccount(t.Context(), testTGAdminBot, chat)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := s.ReadTGAdminIdentity(t.Context(), testTGAdminBot, id.ChatID)
		if err != nil {
			t.Fatal(err)
		}
		p := mustTGAdminPreview(t, s, identity, u.ID, TGAdminDisable, 0)
		if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, identity, p); err != nil {
			t.Fatal(err)
		}
		allow := false
		if err := s.UpdateAdminUser(t.Context(), identity.UserID, u.ID, p.revision, AdminUserChanges{AllowOriginal: &allow}); !errors.Is(err, ErrAdminUserConflict) {
			t.Fatalf("web edit with stale revision returned %v", err)
		}
		p = mustTGAdminPreview(t, s, identity, u.ID, TGAdminRestore, 0)
		if err := s.UpdateAdminUser(t.Context(), identity.UserID, u.ID, p.revision, AdminUserChanges{AllowOriginal: &allow}); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, identity, p); !errors.Is(err, ErrTGAdminStale) {
			t.Fatalf("Telegram preview with stale revision returned %v", err)
		}
		p = mustTGAdminPreview(t, s, identity, u.ID, TGAdminRestore, 0)
		active := "active"
		if err := s.UpdateAdminUser(t.Context(), identity.UserID, u.ID, p.revision, AdminUserChanges{Status: &active}); err != nil {
			t.Fatal(err)
		}
		_, after, err := s.ReadTGAccount(t.Context(), testTGAdminBot, chat)
		if err != nil || after.revision != before.revision+2 {
			t.Fatalf("TG authorization revision did not advance for both status changes: %v", err)
		}
		saved, err := s.GetUserByID(u.ID)
		if err != nil || saved.QuotaBytes != u.QuotaBytes || saved.Role != "user" || saved.Status != "active" || saved.AllowOriginal || saved.PasswordHash != "fixture-hash" {
			t.Fatalf("web patch changed unrelated fields: %v", err)
		}
	})
	t.Run("web account editor requires current administrator", func(t *testing.T) {
		assertWebAccountEditorRequiresCurrentAdmin(t, s, target.ID)
	})
	t.Run("album deletion and upload", func(t *testing.T) {
		u, err := s.CreateUser("album-race", "album-race@example.test", "fixture-hash", "user", 8<<20, true)
		if err != nil {
			t.Fatal(err)
		}
		assertAlbumDeleteAndTGUpload(t, s, u.ID)
	})
	t.Run("runtime settings integrity", func(t *testing.T) {
		ctx := t.Context()
		cfg, snap, err := s.ReadSettingsForUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := s.DB().Exec(`UPDATE settings SET v=? WHERE k='system'`, snap.raw); err != nil {
				t.Error(err)
			}
		}()
		// Use the real MySQL TEXT limit, in bytes rather than code points.
		cfg.TGAdminEnabled, cfg.TGAdminWriteEnabled = false, false
		cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = "", ""
		cfg.SiteName = "图床"
		raw, err := encodeSettings(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cfg.SiteName += strings.Repeat("x", 65535-len(raw))
		if err := s.SaveSettingsAsAdmin(ctx, snap, cfg, current.UserID); err != nil {
			t.Fatal(err)
		}
		cfg, limit, err := s.ReadSettingsForUpdate(ctx)
		if err != nil || len(limit.raw) != 65535 {
			t.Fatalf("boundary length %d: %v", len(limit.raw), err)
		}
		cfg.TGAdminEnabled = true
		cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = "read-fixture", "write-fixture"
		if err := s.SaveSettingsAsAdmin(ctx, limit, cfg, current.UserID); err == nil {
			t.Error("reported success for oversized Telegram settings")
		}
		if _, after, err := s.ReadSettingsForUpdate(ctx); err != nil || after.raw != limit.raw {
			t.Fatal("failed save damaged old settings")
		}
		cfg.SiteName = "图床"
		if err := s.SaveSettingsAsAdmin(ctx, limit, cfg, current.UserID); err != nil {
			t.Fatal(err)
		}
		for _, enabled := range []bool{true, false} {
			cfg, before, err := s.ReadSettingsForUpdate(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.TGAdminWriteEnabled = enabled
			cfg.TGAdminWriteEpoch = "write-" + strconv.FormatBool(enabled)
			if err := s.SaveSettingsAsAdmin(ctx, before, cfg, current.UserID); err != nil {
				t.Fatal(err)
			}
			if got := s.GetSettings(); got.TGAdminWriteEnabled != enabled || got.TGAdminWriteEpoch != cfg.TGAdminWriteEpoch {
				t.Fatal("policy write did not persist")
			}
		}
		// A successful SQL status alone does not guarantee an exact write.
		if _, err := s.DB().Exec(`CREATE TRIGGER alter_fixture BEFORE UPDATE ON settings FOR EACH ROW SET NEW.v='{}'`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := s.DB().Exec(`DROP TRIGGER alter_fixture`); err != nil {
				t.Error(err)
			}
		}()
		cfg, before, err := s.ReadSettingsForUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TGAdminEnabled = false
		if err := s.SaveSettingsAsAdmin(ctx, before, cfg, current.UserID); err == nil {
			t.Error("accepted modified settings")
		}
		if _, after, err := s.ReadSettingsForUpdate(ctx); err != nil || after.raw != before.raw {
			t.Fatal("modified settings were not rolled back")
		}
	})
	t.Run("independent settings writers", func(t *testing.T) {
		assertSettingsSnapshotAcrossConnections(t, s, current, target.ID)
	})
	t.Run("settings authorization through commit", func(t *testing.T) {
		assertSettingsSaveRequiresCurrentAdministrator(t, s, current.UserID)
	})
	assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 3)
	t.Run("binding checks Bot configuration at write", func(t *testing.T) {
		assertTelegramBindingChecksCurrentBotAtWrite(t, s, target.ID)
	})
	t.Run("ordinary preferences and upload check authorization at write", func(t *testing.T) {
		assertTGOrdinaryWritesRequireCurrentAccount(t, s)
	})
	t.Run("mixed image deletion", func(t *testing.T) { assertMixedImageDelete(t, s) })
	if _, err := s.DB().Exec(`ALTER TABLE settings ENGINE=MyISAM`); err != nil {
		t.Fatal(err)
	}
	cfg, snapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg.SiteName = "nontransactional change"
	if err := s.SaveSettings(t.Context(), snapshot, cfg); err == nil || s.GetSettings().SiteName == cfg.SiteName {
		t.Fatal("comparison-based save must not write a nontransactional settings table")
	}
}
