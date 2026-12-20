package server

import (
	"net/http"
	"testing"

	"img-lite/internal/tgbot"
)

func TestTelegramBotSettingsRequireExplicitCurrentRevision(t *testing.T) {
	s, admin := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	const path = "/api/app/admin/settings"
	change := map[string]any{"tg_bot_token": "offline-fixture"} // remains disabled; no polling
	resourceCall(t, s, admin.ID, "PUT", path, change, http.StatusConflict)
	change["tg_bot_revision"] = ""
	resourceCall(t, s, admin.ID, "PUT", path, change, http.StatusOK)
	current := s.store.GetSettings()
	if current.TGBotToken != "offline-fixture" || current.TGAdminEpoch == "" || current.TGAdminWriteEpoch == "" {
		t.Fatal("explicit Bot config did not rotate both policy revisions")
	}
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{
		"tg_bot_revision": "", "tg_bot_token": "offline-other-fixture",
	}, http.StatusConflict)
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{
		"site_name": "Renamed", "tg_admin_enabled": true, "tg_admin_epoch": "client-value",
		"tg_admin_write_enabled": true, "tg_admin_write_epoch": "client-value",
	}, http.StatusOK)
	got := s.store.GetSettings()
	if got.SiteName != "Renamed" || got.TGBotToken != current.TGBotToken || got.TGAdminEnabled || got.TGAdminWriteEnabled ||
		got.TGAdminEpoch != current.TGAdminEpoch || got.TGAdminWriteEpoch != current.TGAdminWriteEpoch {
		t.Fatal("unrelated settings changed the saved Bot or its management policy")
	}
}

func TestGeneralSettingsKeepActivePolicyAndBotDisableRevokesIt(t *testing.T) {
	s, admin := protectionStore(t)
	s.tgBot = &tgbot.Manager{}
	cfg := s.store.GetSettings()
	cfg.TGBotEnabled, cfg.TGAdminEnabled, cfg.TGAdminWriteEnabled = true, true, true
	cfg.TGBotToken, cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = "offline-fixture", "read-r1", "write-r1"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/admin/settings"
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{
		"site_name": "New name", "tg_admin_enabled": false, "tg_admin_write_enabled": false,
	}, http.StatusOK)
	got := s.store.GetSettings()
	if got.SiteName != "New name" || !got.TGAdminEnabled || !got.TGAdminWriteEnabled ||
		got.TGBotToken != cfg.TGBotToken || got.TGAdminEpoch != cfg.TGAdminEpoch || got.TGAdminWriteEpoch != cfg.TGAdminWriteEpoch {
		t.Fatal("general save lost active management policy or Bot settings")
	}
	resourceCall(t, s, admin.ID, "PUT", path, map[string]any{
		"tg_bot_revision": cfg.TGAdminEpoch, "tg_bot_enabled": false,
	}, http.StatusOK)
	got = s.store.GetSettings()
	if got.TGBotEnabled || got.TGAdminEnabled || got.TGAdminWriteEnabled ||
		got.TGAdminEpoch == cfg.TGAdminEpoch || got.TGAdminWriteEpoch == cfg.TGAdminWriteEpoch {
		t.Fatal("Bot disable did not revoke both management policies")
	}
}

func TestTelegramAdminWebPolicyRequiresCurrentAdmin(t *testing.T) {
	s, admin := protectionStore(t)
	s.tgBot = tgbot.NewManager(s.store, nil, nil, nil, nil, nil)
	cfg := s.store.GetSettings()
	if cfg.TGAdminEnabled {
		t.Fatal("management default is enabled")
	}
	cfg.TGBotEnabled, cfg.TGBotToken = true, "offline-fixture" // No polling is started.
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	u, err := s.store.CreateUser("ordinary", "ordinary@example.test", "unused", "user", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/admin/tg/policy"
	body := func(on bool, revision string) map[string]any {
		return map[string]any{"enabled": on, "revision": revision}
	}
	resourceCall(t, s, 0, "PUT", path, body(true, ""), http.StatusUnauthorized)
	resourceCall(t, s, u.ID, "PUT", path, body(true, ""), http.StatusForbidden)
	resourceCall(t, s, admin.ID, "PUT", path, body(true, ""), http.StatusOK)
	enabled := s.store.GetSettings()
	if !enabled.TGAdminEnabled || enabled.TGAdminEpoch == "" {
		t.Fatal("policy was not enabled with a new revision")
	}
	resourceCall(t, s, admin.ID, "PUT", path, body(false, enabled.TGAdminEpoch), http.StatusOK)
	disabled := s.store.GetSettings()
	if disabled.TGAdminEnabled || disabled.TGAdminEpoch == enabled.TGAdminEpoch {
		t.Fatal("policy was not revoked")
	}
	resourceCall(t, s, admin.ID, "PUT", path, body(true, enabled.TGAdminEpoch), http.StatusConflict)
	resourceCall(t, s, admin.ID, "POST", "/api/app/admin/tg/confirm", map[string]any{"code": "AAAAAAAAAAAAAAAAAAAAAAAAAA"}, http.StatusBadRequest)
}

func TestTelegramAdminWritePolicyIsIndependentAndDefaultsOff(t *testing.T) {
	s, admin := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.TGBotEnabled, cfg.TGBotToken = true, "offline-fixture"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/admin/tg/policy"
	write := func(on bool, rev string, status int) map[string]any {
		t.Helper()
		return resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"write_enabled": on, "revision": rev}, status)
	}
	write(true, "", http.StatusBadRequest)
	policy := resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"enabled": true, "revision": ""}, http.StatusOK)
	if policy["write_enabled"] != false {
		t.Fatal("opening the panel must default to read-only")
	}
	writeRev, ok := policy["write_revision"].(string)
	if !ok || writeRev == "" {
		t.Fatal("missing write revision")
	}
	updated := write(true, writeRev, http.StatusOK)
	if updated["revision"] != policy["revision"] || updated["write_enabled"] != true || updated["write_revision"] == writeRev {
		t.Fatal("write switch must rotate its own revision without invalidating read-only enrollment")
	}
	write(false, writeRev, http.StatusConflict)
	closed := resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"enabled": false, "revision": updated["revision"]}, http.StatusOK)
	reopened := resourceCall(t, s, admin.ID, "PUT", path, map[string]any{"enabled": true, "revision": closed["revision"]}, http.StatusOK)
	write(false, "", http.StatusConflict)
	if reopened["write_enabled"] != false || reopened["write_revision"] == updated["write_revision"] {
		t.Fatal("reopening must leave writes off and invalidate the previous write revision")
	}
}
