package db

import (
	"errors"
	"testing"
)

func TestWebAccountEditorRequiresCurrentAdmin(t *testing.T) {
	s, _, _, target := tgWriteFixture(t)
	assertWebAccountEditorRequiresCurrentAdmin(t, s, target.ID)
}

func assertWebAccountEditorRequiresCurrentAdmin(t *testing.T, s *Store, targetID int64) {
	t.Helper()
	for _, state := range []struct{ role, status string }{{"user", "active"}, {"admin", "disabled"}} {
		t.Run(state.role+"_"+state.status, func(t *testing.T) {
			actor, err := s.CreateUser("editor-"+state.role, "editor-"+state.role+"@example.test", "fixture-hash", "admin", 0, true)
			if err != nil {
				t.Fatal(err)
			}
			var revision, quota int64
			row := s.DB().QueryRow(`SELECT tg_target_revision, quota_bytes FROM users WHERE id = ?`, targetID)
			if err := row.Scan(&revision, &quota); err != nil {
				t.Fatal(err)
			}
			if err := s.AdminUpdateUser(actor.ID, state.role, state.status, 0, true, ""); err != nil {
				t.Fatal(err)
			}
			newQuota := quota + 1<<20
			err = s.UpdateAdminUser(t.Context(), actor.ID, targetID, revision, AdminUserChanges{QuotaBytes: &newQuota})
			if !errors.Is(err, ErrSettingsAdminRequired) {
				t.Fatalf("non-admin or inactive editor: got %v, want denial", err)
			}
			var savedRevision, savedQuota int64
			row = s.DB().QueryRow(`SELECT tg_target_revision, quota_bytes FROM users WHERE id = ?`, targetID)
			if err := row.Scan(&savedRevision, &savedQuota); err != nil || savedRevision != revision || savedQuota != quota {
				t.Fatalf("denied edit changed target: %v", err)
			}
		})
	}
}
