package db

import (
	"errors"
	"sync"
	"testing"
)

func TestSettingsSaveRequiresCurrentAdministrator(t *testing.T) {
	s, _, actor, _ := tgWriteFixture(t)
	assertSettingsSaveRequiresCurrentAdministrator(t, s, actor.UserID)
}

func assertSettingsSaveRequiresCurrentAdministrator(t *testing.T, a *Store, actorID int64) {
	t.Helper()
	b, err := NewStore(a.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := t.Context()

	for _, change := range []struct{ role, status string }{{"user", "active"}, {"admin", "disabled"}} {
		cfg, snap, err := a.ReadSettingsForUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		before := cfg.TGAdminEpoch
		cfg.TGAdminEpoch = "would-change-read-policy"
		if err := b.AdminUpdateUser(actorID, change.role, change.status, 0, false, ""); err != nil {
			t.Fatal(err)
		}
		denied := a.SaveSettingsAsAdmin(ctx, snap, cfg, actorID)
		if !errors.Is(denied, ErrSettingsAdminRequired) || a.GetSettings().TGAdminEpoch != before {
			t.Fatalf("settings changed without a current active administrator: %v", denied)
		}
		if err := b.AdminUpdateUser(actorID, "admin", "active", 0, true, ""); err != nil {
			t.Fatal(err)
		}
	}
	cfg, snap, err := a.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SiteName = "confirmed settings save"
	if err := a.SaveSettingsAsAdmin(ctx, snap, cfg, actorID); err != nil || a.GetSettings().SiteName != cfg.SiteName {
		t.Fatalf("active administrator could not save: %v", err)
	}
}

func TestSettingsSnapshotAcrossSQLiteConnections(t *testing.T) {
	s, _, actor, target := tgWriteFixture(t)
	assertSettingsSnapshotAcrossConnections(t, s, actor, target.ID)
}

func assertSettingsSnapshotAcrossConnections(t *testing.T, a *Store, actor TGAdminIdentity, target int64) {
	t.Helper()
	b, err := NewStore(a.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if a.DB() == b.DB() || a.Driver() != b.Driver() {
		t.Fatal("test requires independent connections to the same engine")
	}
	ctx := t.Context()
	preview := mustTGAdminPreview(t, a, actor, target, TGAdminDisable, 0)
	left, leftSnapshot, err := a.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	right, rightSnapshot, err := b.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !left.TGAdminWriteEnabled || left.TGAdminWriteEpoch == "" || right.TGAdminWriteEpoch != left.TGAdminWriteEpoch {
		t.Fatal("test requires that both stores observe the current enabled policy")
	}
	left.SiteName = "unrelated draft"
	right.TGAdminEnabled, right.TGAdminWriteEnabled = false, false
	right.TGAdminEpoch, right.TGAdminWriteEpoch = "revoked-read", "revoked-write"
	if err := b.SaveSettings(ctx, rightSnapshot, right); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveSettings(ctx, leftSnapshot, left); !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("stale draft not rejected: %v", err)
	}
	if err := a.ApplyTGAdminWrite(ctx, testTGAdminBot, actor, preview); !errors.Is(err, ErrTGAdminStale) {
		t.Fatalf("old approval was not invalidated: %v", err)
	}
	left, leftSnapshot, err = a.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	right, rightSnapshot, err = b.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	left.SiteName, right.SiteName = "concurrent A", "concurrent B"
	var wg sync.WaitGroup
	start, results := make(chan struct{}), make(chan error, 2)
	wg.Go(func() { <-start; results <- a.SaveSettings(ctx, leftSnapshot, left) })
	wg.Go(func() { <-start; results <- b.SaveSettings(ctx, rightSnapshot, right) })
	close(start)
	wg.Wait()
	close(results)
	var saved int
	for err := range results {
		if err == nil {
			saved++
		} else if !errors.Is(err, ErrSettingsChanged) {
			t.Fatal(err)
		}
	}
	got, err := a.ReadSettings()
	if err != nil || saved != 1 || (got.SiteName != left.SiteName && got.SiteName != right.SiteName) ||
		got.TGAdminEnabled || got.TGAdminWriteEnabled || got.TGAdminEpoch != "revoked-read" || got.TGAdminWriteEpoch != "revoked-write" || got.TGBotToken != testTGAdminBot {
		t.Fatalf("concurrent revisions inconsistent: saves=%d; %v", saved, err)
	}
}
