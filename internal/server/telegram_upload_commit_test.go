package server

import (
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"img-lite/internal/db"
)

func TestTelegramUploadRevocationCleansUncommittedFiles(t *testing.T) {
	s, u := protectionStore(t)
	ctx := t.Context()
	if err := s.store.BindUserTelegram(u.ID, 7441, "fixture"); err != nil {
		t.Fatal(err)
	}
	cfg := s.store.GetSettings()
	cfg.TGBotEnabled, cfg.TGBotToken = true, "offline-storage-fixture"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	_, proof, err := s.store.ReadTGAccount(ctx, cfg.TGBotToken, 7441)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.NewStore(s.store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.UnbindUserTelegram(u.ID); err != nil {
		t.Fatal(err)
	}
	if err := other.BindUserTelegram(u.ID, 7441, "fixture"); err != nil {
		t.Fatal(err)
	}
	no := false
	raw := protectionPNG(t, 32, 32)
	_, err = s.HandleBytesUpload(ctx, "http://example.invalid", "telegram", u, "revoked.png", raw, UploadOverrides{tgAccount: &proof, ConvertWebP: &no})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old proof did not reach commit denial: %v", err)
	}
	for _, name := range []string{"uploads", "thumbs"} {
		dir := filepath.Join(s.store.DataDir(), name)
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				t.Errorf("uncommitted %s object was retained", name)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.store.GetUserByID(u.ID)
	if err != nil || got.UsedBytes != 0 || got.ImageCount != 0 {
		t.Fatalf("revoked upload added an image or a debit: %v", err)
	}
}
