package db

import "testing"

func TestListAlbumsRejectsPartialRows(t *testing.T) {
	s, _, _, u := tgWriteFixture(t)
	for _, desc := range []string{"older", "newer"} {
		if _, err := s.CreateAlbum(u.ID, "Shared", desc); err != nil {
			t.Fatal(err)
		}
	}
	// ListAlbums reads newest first. SQLite overflows only on the second row.
	if _, err := s.DB().Exec(`CREATE TEMP VIEW albums AS
		SELECT id, user_id, name, CASE WHEN description = 'older' THEN abs(-9223372036854775808)
			ELSE description END AS description, cover_key, created_at FROM main.albums`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.DB().Query(`SELECT description FROM albums WHERE user_id = ? ORDER BY id DESC`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var first string
	if !rows.Next() || rows.Scan(&first) != nil || first != "newer" || rows.Next() || rows.Err() == nil {
		t.Fatalf("expected one valid row then an iteration error, first=%q err=%v", first, rows.Err())
	}

	albums, err := s.ListAlbums(u.ID)
	if err == nil || albums != nil {
		t.Fatalf("expected nil list and iteration error, got %d albums, err=%v", len(albums), err)
	}
}
