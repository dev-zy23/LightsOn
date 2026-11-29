package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCustomConfigurationKeepsNewDefaultsAndRejectsExplicitZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Settings.json")
	if err := os.WriteFile(path, []byte(`{"cli":{"systemIntervalSeconds":2}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err != nil || s.SystemIntervalSeconds != 2 || s.InlineDiffMaxTokens <= 0 || s.InlineDiffWorkLimit <= 0 {
		t.Fatalf("older or partial configurations must keep new defaults: %+v, %v", s, err)
	}
	if err := os.WriteFile(path, []byte(`{"cli":{"inlineDiffWorkLimit":0}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("an explicit invalid limit must still be rejected")
	}
}
