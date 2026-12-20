package db

import (
	"database/sql"
	"errors"
	"testing"

	"img-lite/internal/model"
)

func TestTGRestoreRequiresFreshAccount(t *testing.T) {
	s, _, actor, target := tgWriteFixture(t)
	ctx := t.Context()
	const chat int64 = 73351
	if err := s.BindUserTelegram(target.ID, chat, "offline"); err != nil {
		t.Fatal(err)
	}
	_, old, err := s.ReadTGAccount(ctx, testTGAdminBot, chat)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []TGAdminAction{TGAdminDisable, TGAdminRestore} {
		p := mustTGAdminPreview(t, s, actor, target.ID, action, 0)
		if err := s.ApplyTGAdminWrite(ctx, testTGAdminBot, actor, p); err != nil {
			t.Fatal(err)
		}
		if err := s.SetTGAccountMode(ctx, old, true); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("stale proof after %s: %v", action, err)
		}
	}
	_, fresh, err := s.ReadTGAccount(ctx, testTGAdminBot, chat)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetTGAccountMode(ctx, fresh, true); err != nil {
		t.Fatalf("fresh proof rejected: %v", err)
	}
	assertTGAdminTarget(t, s, target.ID, "active", 8<<20, 2)
}

func TestTGOrdinaryWritesRequireCurrentAccount(t *testing.T) {
	s, _, _, _ := tgWriteFixture(t)
	assertTGOrdinaryWritesRequireCurrentAccount(t, s)
}

func assertTGOrdinaryWritesRequireCurrentAccount(t *testing.T, s *Store) {
	t.Helper()
	other, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := t.Context()
	const token = "ordinary-regression-fixture"
	const chat int64 = 85141
	save := func(enabled bool) {
		t.Helper()
		cfg, snap, err := other.ReadSettingsForUpdate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TGBotEnabled, cfg.TGBotToken = enabled, token
		if err := other.SaveSettings(ctx, snap, cfg); err != nil {
			t.Fatal(err)
		}
	}
	save(true)
	u, err := s.CreateUser("ordinary_regression", "ordinary_regression@example.test", "unused", "user", 1024, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID, chat, "offline"); err != nil {
		t.Fatal(err)
	}
	own, err := s.CreateAlbum(u.ID, "original-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	alt, err := s.CreateAlbum(u.ID, "alternate-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	read := func() TGAccount {
		t.Helper()
		_, account, err := s.ReadTGAccount(ctx, token, chat)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	old := read()
	if err := s.SetTGAccountMode(ctx, old, true); err != nil {
		t.Fatal(err)
	}
	if name, err := s.SetTGAccountAlbum(ctx, old, own.ID); err != nil || name != own.Name {
		t.Fatalf("select own album: %v", err)
	}
	save(false)
	save(true)
	img := &model.Image{Key: "tg-ordinary-fixture", StoredPath: "synthetic.png", UserID: u.ID, AlbumID: own.ID, SizeBytes: 7, OriginSizeBytes: 11, Visibility: "public"}
	if err := s.SetTGAccountMode(ctx, old, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old mode write: %v", err)
	}
	if _, err := s.SetTGAccountAlbum(ctx, old, alt.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old album write: %v", err)
	}
	if err := s.InsertTGImage(ctx, img, old, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old upload: %v", err)
	}
	stored, err := s.GetUserByID(u.ID)
	if err != nil || stored.TGAlbumID != own.ID || !stored.Preferences.TGDefaultOriginal || stored.UsedBytes != 0 || stored.ImageCount != 0 {
		t.Fatalf("denied operations changed state: %v", err)
	}
	fresh := read()
	if err := s.InsertTGImage(ctx, img, fresh, true); err != nil {
		t.Fatal(err)
	}
	stored, err = s.GetUserByID(u.ID)
	if err != nil || stored.UsedBytes != img.SizeBytes || stored.ImageCount != 1 || img.ID == 0 {
		t.Fatalf("valid upload did not commit and debit: %v", err)
	}
	if _, err := s.SetTGAccountAlbum(ctx, fresh, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ToggleTGImage(ctx, old, img.Key); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old visibility update: %v", err)
	}
	if _, err := s.DeleteTGImage(ctx, old, img.Key); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old image delete: %v", err)
	}
	prior, err := s.GetImageByKey(img.Key)
	if err != nil || prior.Visibility != "public" {
		t.Fatalf("denied operation changed image: %v", err)
	}
	if toggled, err := s.ToggleTGImage(ctx, fresh, img.Key); err != nil || toggled.Visibility != "private" {
		t.Fatalf("current account could not toggle image: %v", err)
	}
	if deleted, err := s.DeleteTGImage(ctx, fresh, img.Key); err != nil || deleted.StoredPath != img.StoredPath {
		t.Fatalf("current account could not delete image: %v", err)
	}
	if _, err := s.DeleteTGImage(ctx, fresh, img.Key); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("same image deleted twice: %v", err)
	}
	stored, err = s.GetUserByID(u.ID)
	if err != nil || stored.ImageCount != 0 || stored.UsedBytes != 0 {
		t.Fatalf("delete did not commit record and quota in one operation: %v", err)
	}
}
