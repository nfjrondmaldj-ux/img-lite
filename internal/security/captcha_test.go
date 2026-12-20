package security

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestBuiltinChallengeUsesRasterAndSingleUseVerification(t *testing.T) {
	m := NewCaptchaManager()
	id, data := m.GenerateBuiltin()
	encoded, ok := strings.CutPrefix(data, "data:image/png;base64,")
	if !ok {
		t.Error("builtin challenge must be a PNG data URL")
	} else {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil || img.Bounds().Dx() != 132 || img.Bounds().Dy() != 42 {
			t.Fatalf("expected a decodable 132x42 challenge: %v", err)
		}
	}
	answer := m.items[id].answer
	if len(answer) != 4 || !m.VerifyBuiltin(id, strings.ToUpper(answer)) || m.VerifyBuiltin(id, answer) {
		t.Fatal("challenge must accept its answer once, case-insensitively")
	}
	id, _ = m.GenerateBuiltin()
	old := m.items[id]
	old.expiresAt = time.Now().Add(-time.Second).Unix()
	m.items[id] = old
	if m.VerifyBuiltin(id, old.answer) {
		t.Fatal("expired challenge was accepted")
	}
	id, _ = m.GenerateBuiltin()
	answer = m.items[id].answer
	if m.VerifyBuiltin(id, "wrong") || m.VerifyBuiltin(id, answer) {
		t.Fatal("a wrong answer must still consume the challenge")
	}
}
