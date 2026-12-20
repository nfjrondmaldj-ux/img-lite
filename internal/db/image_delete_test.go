package db

import (
	"database/sql"
	"errors"
	"testing"

	"img-lite/internal/model"
)

func TestDeleteRequiresActualRowAndQuotaCommit(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		bot           bool
	}{
		{"web skipped row", `BEFORE DELETE ON images BEGIN SELECT RAISE(IGNORE); END`, false},
		{"bot skipped row", `BEFORE DELETE ON images BEGIN SELECT RAISE(IGNORE); END`, true},
		{"web refund error", `BEFORE UPDATE OF used_bytes ON users BEGIN SELECT RAISE(ABORT,'rollback'); END`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, target := tgWriteFixture(t)
			if err := s.BindUserTelegram(target.ID, 7882, "fixture"); err != nil {
				t.Fatal(err)
			}
			_, account, err := s.ReadTGAccount(t.Context(), testTGAdminBot, 7882)
			if err != nil {
				t.Fatal(err)
			}
			img := &model.Image{Key: "delete-check", UserID: target.ID, SizeBytes: 7, StoredPath: "test.png"}
			if err := s.InsertImage(img); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(`CREATE TRIGGER fail_delete ` + tc.trigger); err != nil {
				t.Fatal(err)
			}
			if tc.bot {
				if deleted, err := s.DeleteTGImage(t.Context(), account, img.Key); err == nil || deleted.Key != "" {
					t.Error("Bot reported a skipped delete")
				}
			} else {
				removed, err := s.PopImagesForDelete([]string{img.Key}, target.ID, false)
				if len(removed) != 0 || (tc.name == "web refund error" && err == nil) {
					t.Error("Web returned uncommitted images for cleanup")
				}
			}
			u, err := s.GetUserByID(target.ID)
			if err != nil || u.UsedBytes != 7 || u.ImageCount != 1 {
				t.Error("failed deletion changed quota or image count")
			}
		})
	}
}

func TestMixedImageDelete(t *testing.T) {
	s, _, _, _ := tgWriteFixture(t)
	assertMixedImageDelete(t, s)
}

func assertMixedImageDelete(t *testing.T, s *Store) {
	t.Helper()
	other, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	cfg, err := s.ReadSettings()
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser("mixed_delete", "mixed_delete@example.test", "unused", "user", 1024, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID, 87562, "mixed"); err != nil {
		t.Fatal(err)
	}
	_, account, err := other.ReadTGAccount(t.Context(), cfg.TGBotToken, 87562)
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range []*model.Image{{Key: "keep-mixed", UserID: u.ID, SizeBytes: 19, StoredPath: "keep.png"}, {Key: "race-mixed", UserID: u.ID, SizeBytes: 7, StoredPath: "race.png"}} {
		if err := s.InsertImage(img); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	type result struct {
		img model.Image
		err error
	}
	bot := make(chan result, 1)
	go func() {
		<-start
		img, err := other.DeleteTGImage(t.Context(), account, "race-mixed")
		bot <- result{img, err}
	}()
	close(start)
	removed, webErr := s.PopImagesForDelete([]string{"race-mixed", "race-mixed"}, u.ID, false)
	b := <-bot
	if webErr != nil && len(removed) != 0 || b.err != nil && b.img.Key != "" {
		t.Fatal("failed transaction returned cleanup work")
	}
	if len(removed) == 1 {
		if removed[0].Key != "race-mixed" || b.err == nil {
			t.Fatal("multiple delete winners")
		}
	} else if len(removed) != 0 || b.err != nil || b.img.Key != "race-mixed" {
		t.Fatalf("missing delete winner: %v / %v", webErr, b.err)
	}
	stored, err := s.GetUserByID(u.ID)
	if err != nil || stored.UsedBytes != 19 || stored.ImageCount != 1 {
		t.Fatal("mixed delete did not refund exactly once")
	}
	if _, err := s.GetImageByKey("race-mixed"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("image still present: %v", err)
	}
}
