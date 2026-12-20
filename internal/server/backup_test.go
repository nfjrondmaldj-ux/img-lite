package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"img-lite/internal/model"
)

func backupRequest(t *testing.T, s *Server, adminID int64) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/app/admin/backup", nil).WithContext(t.Context())
	cookie := httptest.NewRecorder()
	s.setSessionCookie(cookie, r, adminID)
	r.AddCookie(cookie.Result().Cookies()[0])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestBackupExportsEveryImageAndSQLiteSnapshot(t *testing.T) {
	s, admin := protectionStore(t)
	const count = 205
	for i := range count {
		key := fmt.Sprintf("fixture-%04d", i)
		img := &model.Image{Key: key, StoredPath: key + ".png", UserID: admin.ID, SizeBytes: 1, OriginSizeBytes: 1}
		if err := s.store.InsertImage(img); err != nil {
			t.Fatal(err)
		}
	}
	w := backupRequest(t, s, admin.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("backup returned HTTP %d", w.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	r, err := zr.Open("metadata_snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var metadata struct {
		Images []model.Image `json:"images"`
	}
	if err := json.NewDecoder(r).Decode(&metadata); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, img := range metadata.Images {
		if seen[img.Key] {
			t.Errorf("duplicate image key %q", img.Key)
		}
		seen[img.Key] = true
	}
	if len(seen) != count {
		t.Errorf("backup exported %d distinct images, want %d", len(seen), count)
	}
	db, err := zr.Open("img-lite.sqlite.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const magic = "SQLite format 3\x00"
	header := make([]byte, len(magic))
	if n, err := db.Read(header); err != nil || n != len(magic) || string(header) != magic {
		t.Fatalf("backup has no SQLite file header: %v", err)
	}
}

func TestBackupReportsAnExportFailureBeforeSendingZIPHeaders(t *testing.T) {
	s, admin := protectionStore(t)
	// Force a metadata read failure on a disposable test database.
	if _, err := s.store.DB().Exec(`ALTER TABLE images RENAME TO fixture_unavailable_images`); err != nil {
		t.Fatal(err)
	}
	w := backupRequest(t, s, admin.ID)
	if w.Code != http.StatusInternalServerError || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("incomplete export returned HTTP %d or attachment headers", w.Code)
	}
}
