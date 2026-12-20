package db

import (
	"runtime"
	"testing"
	"time"
)

func TestPermissionWritesHoldMigrationLeaseThroughDatabaseWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(*Store, int64) error
	}{
		{"create", func(s *Store, _ int64) error {
			_, err := s.CreateUser("new-user", "new-user@example.test", "unused", "user", 0, false)
			return err
		}},
		{"bind", func(s *Store, id int64) error { return s.BindUserTelegram(id, 102, "owner") }},
		{"unbind", func(s *Store, id int64) error { return s.UnbindUserTelegram(id) }},
		{"password", func(s *Store, id int64) error { return s.UpdateUserPassword(id, "fixture-hash") }},
		{"disable-and-demote", func(s *Store, id int64) error { return s.AdminUpdateUser(id, "user", "disabled", 0, false, "") }},
		{"delete", func(s *Store, id int64) error { return s.DeleteUser(id) }},
		{"settings", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			u, err := s.CreateUser("owner", "owner@example.test", "unused", "admin", 0, false)
			if err != nil {
				t.Fatal(err)
			}
			write := tc.write
			if write == nil {
				cfg, snapshot, err := s.ReadSettingsForUpdate(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				write = func(s *Store, _ int64) error { return s.SaveSettings(t.Context(), snapshot, cfg) }
			}
			conn := s.DB()
			// Pin SQLite's only connection so the permission write can start
			// but cannot complete while we check the migration exclusion.
			blocker, err := conn.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			initial := conn.Stats().WaitCount
			done := make(chan error, 1)
			go func() { done <- write(s, u.ID) }()
			until := time.Now().Add(3 * time.Second)
			for conn.Stats().WaitCount == initial && time.Now().Before(until) {
				runtime.Gosched()
			}
			queued := conn.Stats().WaitCount > initial
			migrationCanEnter := s.mu.TryLock()
			if migrationCanEnter {
				s.mu.Unlock()
			}
			if err := blocker.Close(); err != nil {
				t.Error(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("permission write did not finish")
			}
			if !queued {
				t.Fatal("permission write did not reach the SQLite connection pool")
			}
			if migrationCanEnter {
				t.Error("migration could start copying before the pending permission write finished")
			}
		})
	}
}
