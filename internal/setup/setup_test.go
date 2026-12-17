package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallPreservesExistingHooksAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	// Pre-populate ~/.gemini/config/hooks.json with an existing hook group.
	agyPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(agyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyPath, []byte(`{"existing-plugin":{"Stop":[{"type":"command","command":"echo keep"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	changes, err := Install(Options{HomeDir: home, BinaryPath: "/usr/local/bin/trex"})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if len(changes) != 5 {
		t.Fatalf("expected 5 targets, got %d", len(changes))
	}

	// Verify existing agy plugin was preserved alongside trex.
	raw, err := os.ReadFile(agyPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if _, ok := parsed["existing-plugin"]; !ok {
		t.Fatal("existing-plugin was lost")
	}
	if _, ok := parsed["trex"]; !ok {
		t.Fatal("trex hook group missing")
	}

	// Second install must report every target as unchanged.
	changes2, err := Install(Options{HomeDir: home, BinaryPath: "/usr/local/bin/trex"})
	if err != nil {
		t.Fatalf("second Install failed: %v", err)
	}
	for _, c := range changes2 {
		if c.Action != "unchanged" {
			t.Errorf("target %s action=%q want unchanged on second run", c.Target, c.Action)
		}
	}
}
