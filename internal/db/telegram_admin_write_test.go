package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"img-lite/internal/model"
)

const testTGAdminBot = "isolated-db-bot"

func saveFixtureSettings(t *testing.T, s *Store, cfg model.SystemSettings) error {
	t.Helper()
	_, snapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		return err
	}
	return s.SaveSettings(t.Context(), snapshot, cfg)
}

func tgWriteFixture(t *testing.T) (*Store, model.SystemSettings, TGAdminIdentity, *model.User) {
	t.Helper()
	s := makeTGStore(t)
	actor, err := s.CreateUser("actor", "actor@example.test", "actor-hash", "admin", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.CreateUser("target", "target@example.test", "target-hash", "user", 8<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(actor.ID, 3456, "actor"); err != nil {
		t.Fatal(err)
	}
	cfg := model.DefaultSettings()
	cfg.TGBotEnabled, cfg.TGAdminEnabled, cfg.TGAdminWriteEnabled = true, true, true
	cfg.TGBotToken, cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = testTGAdminBot, "read-r1", "write-r1"
	if err := saveFixtureSettings(t, s, cfg); err != nil {
		t.Fatal(err)
	}
	id, err := s.ReadTGAdminIdentity(t.Context(), testTGAdminBot, 3456)
	if err != nil {
		t.Fatal(err)
	}
	return s, cfg, id, target
}

func mustTGAdminPreview(t *testing.T, s *Store, id TGAdminIdentity, target int64, action TGAdminAction, quotaMiB int64) TGAdminPreview {
	t.Helper()
	p, err := s.PreviewTGAdminWrite(t.Context(), testTGAdminBot, id, target, action, quotaMiB)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func assertTGAdminTarget(t *testing.T, s *Store, target int64, status string, quota int64, auditCount int) {
	t.Helper()
	u, err := s.GetUserByID(target)
	if err != nil {
		t.Fatal(err)
	}
	if u.Status != status || u.QuotaBytes != quota || u.Role != "user" || !u.AllowOriginal || u.PasswordHash != "target-hash" {
		t.Fatal("account did not match expected status/quota or unrelated fields changed")
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM tg_admin_audit`).Scan(&n); err != nil || n != auditCount {
		t.Fatalf("audit count = %d, want %d: %v", n, auditCount, err)
	}
}

func TestTGAdminWriteCommitsAtMostOnce(t *testing.T) {
	s, _, id, target := tgWriteFixture(t)
	p := mustTGAdminPreview(t, s, id, target.ID, TGAdminDisable, 0)
	if p.Target().ID != target.ID || p.OldValue() != "active" || p.NewValue() != "disabled" {
		t.Fatal("preview values not bound to the selected account")
	}
	assertTGAdminTarget(t, s, target.ID, "active", 8<<20, 0)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { results <- s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, p) })
	}
	wg.Wait()
	close(results)
	applied := 0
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
	assertTGAdminTarget(t, s, target.ID, "disabled", 8<<20, 1)
	var actor, affected, at int64
	var action, old, next, result string
	if err := s.DB().QueryRow(`SELECT actor_id,target_id,action,old_value,new_value,result,created_at FROM tg_admin_audit`).Scan(&actor, &affected, &action, &old, &next, &result, &at); err != nil || actor != id.UserID || affected != target.ID || action != "disable" || old != "active" || next != "disabled" || result != "applied" || at <= 0 {
		t.Fatalf("audit missing or incorrect: %v", err)
	}
	p = mustTGAdminPreview(t, s, id, target.ID, TGAdminRestore, 0)
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, p); err != nil {
		t.Fatal(err)
	}
	p = mustTGAdminPreview(t, s, id, target.ID, TGAdminQuota, 16)
	if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, p); err != nil {
		t.Fatal(err)
	}
	assertTGAdminTarget(t, s, target.ID, "active", 16<<20, 3)
}

func TestTGAdminWriteRevocationAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *Store, model.SystemSettings, TGAdminIdentity, *model.User, *TGAdminPreview)
	}{
		{"write epoch", func(t *testing.T, s *Store, cfg model.SystemSettings, _ TGAdminIdentity, _ *model.User, _ *TGAdminPreview) {
			cfg.TGAdminWriteEpoch = "write-r2"
			if err := saveFixtureSettings(t, s, cfg); err != nil {
				t.Fatal(err)
			}
		}},
		{"admin disabled", func(t *testing.T, s *Store, _ model.SystemSettings, id TGAdminIdentity, _ *model.User, _ *TGAdminPreview) {
			if err := s.AdminUpdateUser(id.UserID, "admin", "disabled", 0, true, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"binding revision", func(t *testing.T, s *Store, _ model.SystemSettings, id TGAdminIdentity, _ *model.User, _ *TGAdminPreview) {
			if err := s.UnbindUserTelegram(id.UserID); err != nil {
				t.Fatal(err)
			}
			if err := s.BindUserTelegram(id.UserID, id.ChatID, "actor"); err != nil {
				t.Fatal(err)
			}
		}},
		{"web round trip", func(t *testing.T, s *Store, _ model.SystemSettings, _ TGAdminIdentity, u *model.User, _ *TGAdminPreview) {
			for _, quota := range []int64{16 << 20, u.QuotaBytes} {
				if err := s.AdminUpdateUser(u.ID, "user", "active", quota, true, ""); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"expired", func(t *testing.T, _ *Store, _ model.SystemSettings, _ TGAdminIdentity, _ *model.User, p *TGAdminPreview) {
			p.until = time.Now().Add(-time.Second)
		}},
		{"audit write fails", func(t *testing.T, s *Store, _ model.SystemSettings, _ TGAdminIdentity, _ *model.User, _ *TGAdminPreview) {
			if _, err := s.DB().Exec(`CREATE TRIGGER reject_tg_audit BEFORE INSERT ON tg_admin_audit BEGIN SELECT RAISE(ABORT, 'synthetic audit failure'); END`); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, cfg, id, target := tgWriteFixture(t)
			p := mustTGAdminPreview(t, s, id, target.ID, TGAdminDisable, 0)
			tc.mutate(t, s, cfg, id, target, &p)
			if err := s.ApplyTGAdminWrite(t.Context(), testTGAdminBot, id, p); err == nil {
				t.Fatal("write should have been rejected")
			}
			assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 0)
		})
	}
}

func TestTGAdminWritePreviewRestrictions(t *testing.T) {
	s, cfg, id, target := tgWriteFixture(t)
	ctx := t.Context()
	other, err := s.CreateUser("other", "other@example.test", "other-hash", "admin", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{id.UserID, other.ID} {
		if _, err := s.PreviewTGAdminWrite(ctx, testTGAdminBot, id, uid, TGAdminDisable, 0); err == nil {
			t.Fatal("administrator was a writable target")
		}
	}
	for _, quota := range []int64{-1, 0, 1048577} {
		if _, err := s.PreviewTGAdminWrite(ctx, testTGAdminBot, id, target.ID, TGAdminQuota, quota); err == nil {
			t.Fatal("out-of-range quota was accepted")
		}
	}
	p := mustTGAdminPreview(t, s, id, target.ID, TGAdminQuota, 4)
	s.AdjustUserUsedBytes(target.ID, 5<<20)
	if err := s.ApplyTGAdminWrite(ctx, testTGAdminBot, id, p); err == nil {
		t.Fatal("quota below live usage was accepted")
	}
	cfg.TGAdminWriteEnabled = false
	if err := saveFixtureSettings(t, s, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PreviewTGAdminWrite(ctx, testTGAdminBot, id, target.ID, TGAdminDisable, 0); err == nil {
		t.Fatal("disabled write policy allowed a preview")
	}
	assertTGAdminTarget(t, s, target.ID, "active", target.QuotaBytes, 0)
}

func TestTGAdminWriteRejectsSwappedStore(t *testing.T) {
	s, _, id, target := tgWriteFixture(t)
	p := mustTGAdminPreview(t, s, id, target.ID, TGAdminDisable, 0)
	replacement, _, replacementID, _ := tgWriteFixture(t)
	s.mu.Lock()
	oldDB := s.db
	s.db = replacement.DB()
	s.mu.Unlock()
	t.Cleanup(func() { s.mu.Lock(); s.db = oldDB; s.mu.Unlock() })
	if err := s.ApplyTGAdminWrite(context.Background(), testTGAdminBot, replacementID, p); err == nil {
		t.Fatal("a preview from the old database was accepted")
	}
	assertTGAdminTarget(t, replacement, target.ID, "active", target.QuotaBytes, 0)
}
