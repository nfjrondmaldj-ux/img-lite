package server

import (
	"testing"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func saveFixtureSettings(t *testing.T, s *db.Store, cfg model.SystemSettings) error {
	t.Helper()
	_, snapshot, err := s.ReadSettingsForUpdate(t.Context())
	if err != nil {
		return err
	}
	return s.SaveSettings(t.Context(), snapshot, cfg)
}
