package storage

import "testing"

func TestCleanRelPath(t *testing.T) {
	for _, path := range []string{"", ".", "../file.png", `..\file.png`, "a/../../file.png"} {
		if _, err := CleanRelPath(path); err == nil {
			t.Errorf("expected rejection for %q", path)
		}
	}
	for _, path := range []string{"2026/12/photo.png", `/2026\12\photo.png`, "2026/./12//photo.png"} {
		if got, err := CleanRelPath(path); err != nil || got != "2026/12/photo.png" {
			t.Errorf("CleanRelPath(%q) = %q, %v", path, got, err)
		}
	}
}
