package db

import (
	"database/sql"
	"errors"
	"testing"

	"img-lite/internal/model"
)

func TestAlbumDeleteRollsBackAndClearsDefault(t *testing.T) {
	s, _, _, u := tgWriteFixture(t)
	album, err := s.CreateAlbum(u.ID, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	const chat = 56123
	if err := s.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	_, account, err := s.ReadTGAccount(t.Context(), testTGAdminBot, chat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetTGAccountAlbum(t.Context(), account, album.ID); err != nil {
		t.Fatal(err)
	}
	img := &model.Image{Key: "album-delete-fixture", UserID: u.ID, AlbumID: album.ID, SizeBytes: 7, StoredPath: "fixture.png"}
	if err := s.InsertTGImage(t.Context(), img, account, false); err != nil {
		t.Fatal(err)
	}
	share, err := s.CreateAlbumShare(album.ID, u.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`CREATE TRIGGER reject_album_delete BEFORE DELETE ON albums BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAlbum(album.ID, u.ID, false); err == nil {
		t.Fatal("delete reported success after transaction failure")
	}
	examine := func(wantAlbum int64, shareExists bool) {
		t.Helper()
		stored, err := s.GetImageByKey(img.Key)
		if err != nil || stored.AlbumID != wantAlbum {
			t.Errorf("image has unexpected album after delete: %v", err)
		}
		user, err := s.GetUserByID(u.ID)
		if err != nil || user.UsedBytes != img.SizeBytes || user.TGAlbumID != wantAlbum {
			t.Errorf("default album or quota incorrect after delete: %v", err)
		}
		if _, err := s.GetAlbumShareByCode(share.Code); (err == nil) != shareExists {
			t.Errorf("share lifecycle differs from album: %v", err)
		}
	}
	examine(album.ID, true)
	if _, err := s.DB().Exec(`DROP TRIGGER reject_album_delete`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAlbum(album.ID, u.ID, false); err != nil {
		t.Fatal(err)
	}
	examine(0, false)
	if _, err := s.SetTGAccountAlbum(t.Context(), account, album.ID); err == nil {
		t.Error("deleted album still accepted as default")
	}
	img.Key = "late-upload-fixture"
	if err := s.InsertTGImage(t.Context(), img, account, false); err == nil {
		t.Error("deleted album accepted by upload")
	}
}

func TestAlbumDeleteAndTGUploadUseCommonBoundary(t *testing.T) {
	s, _, _, u := tgWriteFixture(t)
	assertAlbumDeleteAndTGUpload(t, s, u.ID)
}

func assertAlbumDeleteAndTGUpload(t *testing.T, s *Store, ownerID int64) {
	t.Helper()
	other, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	const chat = 48155
	if err := s.BindUserTelegram(ownerID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	_, account, err := other.ReadTGAccount(t.Context(), testTGAdminBot, chat)
	if err != nil {
		t.Fatal(err)
	}
	album, err := s.CreateAlbum(ownerID, "parallel-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.SetTGAccountAlbum(t.Context(), account, album.ID); err != nil {
		t.Fatal(err)
	}
	start, result := make(chan struct{}), make(chan error, 1)
	img := &model.Image{Key: "parallel-album-fixture", UserID: ownerID, AlbumID: album.ID, SizeBytes: 7, StoredPath: "parallel-fixture.png"}
	go func() {
		<-start
		result <- other.InsertTGImage(t.Context(), img, account, false)
	}()
	close(start)
	deleteErr := s.DeleteAlbum(album.ID, ownerID, false)
	uploadErr := <-result
	if deleteErr != nil || (uploadErr != nil && !errors.Is(uploadErr, sql.ErrNoRows)) {
		t.Fatalf("unexpected delete/upload outcome: %v / %v", deleteErr, uploadErr)
	}
	var used int64
	stored, err := s.GetImageByKey(img.Key)
	if uploadErr == nil {
		if err != nil || stored.AlbumID != 0 {
			t.Fatalf("committed upload retained a deleted album: %v", err)
		}
		used = img.SizeBytes
		if err := s.BatchUpdateImages([]string{img.Key}, ownerID, false, &album.ID, nil); err == nil {
			t.Fatal("batch move accepted a deleted album")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("denied upload left a record: %v", err)
	}
	u, err := s.GetUserByID(ownerID)
	if err != nil || u.TGAlbumID != 0 || u.UsedBytes != used {
		t.Fatalf("default album or quota inconsistent after delete/upload: %v", err)
	}
	if _, err := s.CreateAlbumShare(album.ID, ownerID, "", 0); err == nil {
		t.Fatal("share accepted a deleted album")
	}
}
