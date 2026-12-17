package bridge

import (
	"context"
	"strings"
	"testing"

	"github.com/aaaxn/trex/internal/config"
	"github.com/aaaxn/trex/internal/store"
)

func TestRecursionGuardRefusesNestedSpawnByDefault(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := New(config.DefaultConfig(), st)

	// Simulate running inside a depth-1 worker whose parent did NOT grant --allow-nested.
	t.Setenv("TREX_DEPTH", "1")
	t.Setenv("TREX_MAX_DEPTH", "1")

	// Even if the child tries to pass --allow-nested itself, it must still be refused.
	_, err = b.Spawn(context.Background(), SpawnRequest{
		Harness:     "shell",
		Prompt:      "echo hi",
		AllowNested: true,
	})
	if err == nil || !strings.Contains(err.Error(), "recursion guard") {
		t.Fatalf("expected recursion guard error, got %v", err)
	}
}

func TestParseModelTarget(t *testing.T) {
	m, h := ParseModelTarget("opus@agy")
	if m != "opus" || h != "agy" {
		t.Fatalf("got (%q, %q), want (opus, agy)", m, h)
	}
	m, h = ParseModelTarget("deepseek flash")
	if m != "deepseek flash" || h != "" {
		t.Fatalf("got (%q, %q), want (deepseek flash, '')", m, h)
	}
}
