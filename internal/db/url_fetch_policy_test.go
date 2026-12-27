package db

import (
	"testing"

	"img-lite/internal/model"
)

func TestPersistURLFetchPolicy(t *testing.T) {
	user := &model.User{Role: "user", Status: "active"}
	admin := &model.User{Role: "admin", Status: "active"}
	legacy, err := decodeSettings(SettingsSnapshot{exists: true, raw: `{"allow_guest_upload":true}`})
	if err != nil || legacy.URLFetchPolicy != "users" || !legacy.AllowsURLFetch(user) || legacy.AllowsURLFetch(nil) {
		t.Fatal("legacy site must allow users only", err)
	}
	for _, v := range []string{`"future"`, `""`, `null`, `123`} {
		cfg, err := decodeSettings(SettingsSnapshot{exists: true, raw: `{"url_fetch_policy":` + v + `}`})
		if err == nil && (cfg.AllowsURLFetch(user) || cfg.AllowsURLFetch(admin) || cfg.AllowsURLFetch(nil)) {
			t.Errorf("invalid policy %s authorized a fetch", v)
		}
	}
}
