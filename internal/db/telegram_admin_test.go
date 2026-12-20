package db

import (
	"database/sql"
	"errors"
	"testing"
)

func TestTelegramBindingChecksCurrentBotAtWrite(t *testing.T) {
	s, _, _, target := tgWriteFixture(t)
	assertTelegramBindingChecksCurrentBotAtWrite(t, s, target.ID)
}

func assertTelegramBindingChecksCurrentBotAtWrite(t *testing.T, s *Store, uid int64) {
	t.Helper()
	other, err := NewStore(s.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := t.Context()
	const chatID int64 = 9012
	const newToken = "fixture-replacement-bot"
	proof, err := s.ReadTGBindProof(ctx, s.GetSettings().TGBotToken, uid)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(token string, p TGBindProof) error {
		return s.BindUserTelegramFromBot(ctx, token, p, chatID, "fixture")
	}
	cfg, snapshot, err := other.ReadSettingsForUpdate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TGBotEnabled, cfg.TGBotToken = true, newToken
	if err := other.SaveSettings(ctx, snapshot, cfg); err != nil {
		t.Fatal(err)
	}
	u, err := s.GetUserByID(uid)
	if err != nil {
		t.Fatal(err)
	}
	if err := bind(testTGAdminBot, proof); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale Bot binding was not rejected: %v", err)
	}
	got, err := s.GetUserByID(uid)
	if err != nil || got.TGChatID != u.TGChatID {
		t.Fatalf("rejected binding changed account: %v", err)
	}
	current, err := s.ReadTGBindProof(ctx, newToken, uid)
	if err != nil {
		t.Fatal(err)
	}
	if err := bind(newToken, proof); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old proof accepted with current Bot: %v", err)
	}
	if err := bind(newToken, current); err != nil {
		t.Fatalf("current Bot could not bind: %v", err)
	}
	got, err = s.GetUserByID(uid)
	if err != nil || got.TGChatID != chatID {
		t.Fatalf("current binding not committed: %v", err)
	}
	if err := bind(newToken, current); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("binding proof was not invalidated by successful use: %v", err)
	}
}

func makeTGStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestTGAdminTargetRevisionTracksWebUpdates(t *testing.T) {
	s := makeTGStore(t)
	u, err := s.CreateUser("target", "target@example.test", "unused", "user", 8<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	revision := func() int64 {
		t.Helper()
		var rev int64
		if err := s.DB().QueryRow(`SELECT tg_target_revision FROM users WHERE id = ?`, u.ID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	for _, quota := range []int64{16 << 20, 8 << 20} {
		if err := s.AdminUpdateUser(u.ID, "user", "active", quota, false, ""); err != nil {
			t.Fatal(err)
		}
	}
	if after := revision(); after != before+2 {
		t.Fatalf("web changes and reversals must invalidate previews: %d → %d", before, after)
	}
}

func TestTelegramBindFailureKeepsExistingBinding(t *testing.T) {
	s := makeTGStore(t)
	u, err := s.CreateUser("admin", "admin@example.test", "unused", "admin", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	const chat = 10101
	if err := s.BindUserTelegram(u.ID, chat, "example"); err != nil {
		t.Fatal(err)
	}
	if err := s.BindUserTelegram(u.ID+100, chat, "example"); err == nil {
		t.Error("binding a nonexistent account succeeded")
	}
	bound, err := s.GetUserByTGChatID(chat)
	if err != nil || bound.ID != u.ID {
		t.Fatalf("failed bind displaced the existing account: %v, %v", bound, err)
	}
}
