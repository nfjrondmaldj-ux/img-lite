package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"img-lite/internal/db"
)

func readAdminUserRevision(t *testing.T, s *Server, adminID, targetID int64) *string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/app/admin/users", nil)
	c := httptest.NewRecorder()
	s.setSessionCookie(c, r, adminID)
	r.AddCookie(c.Result().Cookies()[0])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var list struct {
		Data []struct {
			ID       int64   `json:"id"`
			Revision *string `json:"revision"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != http.StatusOK || err != nil {
		t.Fatalf("read user list: HTTP %d, %v", w.Code, err)
	}
	for _, u := range list.Data {
		if u.ID == targetID {
			return u.Revision
		}
	}
	t.Fatal("target missing from admin list")
	return nil
}

func TestRoleChangePreservesOriginalGrant(t *testing.T) {
	s, admin := protectionStore(t)
	target, err := s.store.CreateUser("original", "original@example.invalid", "fixture-hash", "user", 8<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/app/admin/users/%d", target.ID)
	for _, grant := range []bool{false, true, false} {
		rev := readAdminUserRevision(t, s, admin.ID, target.ID)
		resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{"revision": *rev, "role": "admin"}, http.StatusOK)
		list, err := s.store.ListAdminUsers()
		if err != nil {
			t.Fatal(err)
		}
		var stored *bool
		for _, row := range list {
			if row.ID != target.ID {
				continue
			}
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var edit struct {
				Grant *bool `json:"original_granted"`
			}
			if err := json.Unmarshal(raw, &edit); err != nil {
				t.Fatal(err)
			}
			if !row.AllowOriginal || row.Role != "admin" {
				t.Fatal("admin lost effective permission")
			}
			stored = edit.Grant
		}
		if stored == nil || *stored != target.AllowOriginal {
			t.Fatal("editor cannot distinguish the saved grant from admin privileges")
		}
		rev = readAdminUserRevision(t, s, admin.ID, target.ID)
		resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{"revision": *rev, "role": "user", "allow_original": grant}, http.StatusOK)
		target, err = s.store.GetUserByID(target.ID)
		if err != nil || target.Role != "user" || target.AllowOriginal != grant || s.store.GetSettings().AllowsOriginal(target) != grant {
			t.Fatalf("demoted account should have original grant=%v: %v", grant, err)
		}
	}
}

func TestDirectAdminCreationKeepsRolePrivilegeSeparateFromOriginalGrant(t *testing.T) {
	s, admin := protectionStore(t)
	for _, grant := range []bool{false, true} {
		t.Run(fmt.Sprint(grant), func(t *testing.T) {
			name := fmt.Sprintf("direct-%t", grant)
			payload, err := json.Marshal(map[string]any{
				"username": name, "email": name + "@example.invalid", "password": "local-fixture", "role": "admin", "allow_original": grant,
			})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/app/admin/users", bytes.NewReader(payload))
			c := httptest.NewRecorder()
			s.setSessionCookie(c, r, admin.ID)
			r.AddCookie(c.Result().Cookies()[0])
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("create user: HTTP %d", w.Code)
			}
			list, err := s.store.ListAdminUsers()
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range list {
				if u.Username != name {
					continue
				}
				if u.Role != "admin" || !u.AllowOriginal || u.OriginalGranted != grant {
					t.Errorf("new admin: role=%s effective=%t stored=%t; want stored=%t", u.Role, u.AllowOriginal, u.OriginalGranted, grant)
				}
				path := fmt.Sprintf("/api/app/admin/users/%d", u.ID)
				resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{
					"role": "user", "revision": fmt.Sprint(u.Revision),
				}, http.StatusOK)
				current, err := s.store.GetUserByID(u.ID)
				if err != nil || current.Role != "user" || current.AllowOriginal != grant || s.store.GetSettings().AllowsOriginal(current) != grant {
					t.Fatalf("demoted user should retain only the explicit grant=%t: %v", grant, err)
				}
				return
			}
			t.Fatal("new admin missing from admin list")
		})
	}
}

func TestAdminUserEditRejectsStaleTelegramChanges(t *testing.T) {
	s, admin := protectionStore(t)
	target, err := s.store.CreateUser("ordinary", "ordinary@example.invalid", "fixture-hash", "user", 8<<20, true)
	if err != nil {
		t.Fatal(err)
	}
	rev := readAdminUserRevision(t, s, admin.ID, target.ID)
	if err := s.store.BindUserTelegram(admin.ID, 3456, "fixture"); err != nil {
		t.Fatal(err)
	}
	cfg := s.store.GetSettings()
	cfg.TGBotEnabled, cfg.TGAdminEnabled, cfg.TGAdminWriteEnabled = true, true, true
	cfg.TGBotToken, cfg.TGAdminEpoch, cfg.TGAdminWriteEpoch = "offline-fixture", "read-r1", "write-r1"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	actor, err := s.store.ReadTGAdminIdentity(t.Context(), cfg.TGBotToken, 3456)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(action db.TGAdminAction, quota int64) {
		t.Helper()
		p, err := s.store.PreviewTGAdminWrite(t.Context(), cfg.TGBotToken, actor, target.ID, action, quota)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.ApplyTGAdminWrite(t.Context(), cfg.TGBotToken, actor, p); err != nil {
			t.Fatal(err)
		}
	}
	apply(db.TGAdminQuota, 12)
	apply(db.TGAdminDisable, 0)
	path := fmt.Sprintf("/api/app/admin/users/%d", target.ID)
	// The old form has the earlier quota and status; saving it must not replace
	// the changes already committed by the other administrator interface.
	draft := map[string]any{"role": "user", "status": "active", "quota_mb": 8, "allow_original": false, "revision": "0"}
	if rev != nil {
		draft["revision"] = *rev
	}
	resourceCall(t, s, admin.ID, http.MethodPut, path, draft, http.StatusConflict)
	current := readAdminUserRevision(t, s, admin.ID, target.ID)
	if rev == nil || current == nil || *current == *rev {
		t.Fatal("admin list did not return the changed revision")
	}
	u, err := s.store.GetUserByID(target.ID)
	if err != nil || u.Status != "disabled" || u.QuotaBytes != 12<<20 || !u.AllowOriginal {
		t.Fatalf("stale form changed committed account fields: %v", err)
	}
	resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{"allow_original": false}, http.StatusConflict)
	resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{"allow_original": false, "revision": *current}, http.StatusOK)
	resourceCall(t, s, admin.ID, http.MethodPut, path, map[string]any{"quota_mb": 2, "revision": *current}, http.StatusConflict)
	u, err = s.store.GetUserByID(target.ID)
	if err != nil || u.Status != "disabled" || u.QuotaBytes != 12<<20 || u.AllowOriginal || u.Role != "user" || u.PasswordHash != "fixture-hash" {
		t.Fatalf("partial save changed unrelated fields: %v", err)
	}
}

func TestWebPreferencesDoNotReplaceTelegramMode(t *testing.T) {
	s, u := protectionStore(t)
	cfg := s.store.GetSettings()
	cfg.TGBotEnabled, cfg.TGBotToken = true, "offline-fixture"
	if err := saveFixtureSettings(t, s.store, cfg); err != nil {
		t.Fatal(err)
	}
	const chat = 43210
	if err := s.store.BindUserTelegram(u.ID, chat, "fixture"); err != nil {
		t.Fatal(err)
	}
	_, account, err := s.store.ReadTGAccount(t.Context(), cfg.TGBotToken, chat)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetTGAccountMode(t.Context(), account, true); err != nil {
		t.Fatal(err)
	}
	const path = "/api/app/profile/preferences"
	res := resourceCall(t, s, u.ID, http.MethodPut, path, map[string]any{
		"preferences": map[string]any{"default_format": "url", "tg_default_original": false},
	}, http.StatusOK)
	p := res["preferences"].(map[string]any)
	if p["tg_default_original"] != true || p["default_format"] != "url" || p["auto_copy"] != true || p["theme"] != "system" {
		t.Fatal("web copy-format save replaced unrelated preferences")
	}
	res = resourceCall(t, s, u.ID, http.MethodPut, path, map[string]any{"tg_default_original": false}, http.StatusOK)
	p = res["preferences"].(map[string]any)
	if p["tg_default_original"] != false || p["default_format"] != "url" {
		t.Fatal("explicit mode selection did not preserve web preferences")
	}
}
