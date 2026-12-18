package server

import (
	"bytes"
	"context"
	"errors"
	"img-lite/internal/model"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRejectedUploadPreservesSameTemplate(t *testing.T) {
	s, u := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.PathTemplate = "constant/cover"
	if err := s.store.SaveSettings(cfg); err != nil {
		t.Fatal(err)
	}
	_, err := s.store.DB().Exec(`CREATE TRIGGER reject_fixture BEFORE INSERT ON images WHEN NEW.origin_name='reject.png' BEGIN SELECT RAISE(ABORT, 'fixture rejected'); END`)
	if err != nil {
		t.Fatal(err)
	}
	raw := protectionPNG(t, 32, 32)
	no := false
	send := func(name string) (*model.Image, error) {
		return s.HandleBytesUpload(t.Context(), "http://example.invalid", "telegram", u, name, raw, UploadOverrides{ConvertWebP: &no})
	}
	first, err := send("prior.png")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.store.DataDir(), "uploads", first.StoredPath)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rejected := make(chan error, 1)
	go func() { _, e := send("reject.png"); rejected <- e }()
	other, err := send("second.png")
	failure := <-rejected
	if failure == nil {
		t.Fatal("trigger did not reject upload")
	}
	after, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(before, after) {
		t.Fatalf("prior object changed: %v", e)
	}
	if err != nil || other.StoredPath == first.StoredPath {
		t.Fatalf("second upload did not receive its own object: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.store.DataDir(), "uploads", other.StoredPath)); err != nil {
		t.Fatal(err)
	}
}

func TestCancelWhileWaitingForUploadTransaction(t *testing.T) {
	s, u := protectionStore(t)
	pool := s.store.DB()
	pool.SetMaxOpenConns(1)
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	img := &model.Image{Key: "cancel", StoredPath: "cancel.png", SizeBytes: 5, OriginSizeBytes: 5, UserID: u.ID}
	done := make(chan error, 1)
	start := pool.Stats().WaitCount
	go func() { done <- s.commitUpload(ctx, img) }()
	deadline := time.Now().Add(2 * time.Second)
	for pool.Stats().WaitCount == start {
		if time.Now().After(deadline) {
			t.Fatal("not waiting for database")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		conn.Close()
		t.Fatalf("cancellation ignored, commit returned %v", <-done)
	}
	conn.Close()
	current, err := s.store.GetUserByID(u.ID)
	if err != nil || current.UsedBytes != u.UsedBytes || img.ID != 0 {
		t.Fatal("unexpected debit or record", err)
	}
}
