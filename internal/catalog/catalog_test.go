package catalog

import "testing"

func sampleEntries() []Entry {
	return []Entry{
		{Harness: "claude", Slug: "claude-opus-x", Name: "Opus X", ShortName: "Opus", Section: "main", Order: 0},
		{Harness: "claude", Slug: "claude-fable-x", Name: "Fable X", ShortName: "Fable", Section: "main", Order: 1},
		{Harness: "claude", Slug: "claude-sonnet-x", Name: "Sonnet X", ShortName: "Sonnet", Section: "main", Order: 2},
		{Harness: "codex", Slug: "gpt-codex-latest", Name: "GPT Codex Latest", Section: "main", Order: 0},
		{Harness: "agy", Slug: "gemini-pro-high", Name: "Gemini Pro (High)", Section: "main", Order: 0},
		{Harness: "agy", Slug: "gemini-pro-low", Name: "Gemini Pro (Low)", Section: "main", Order: 1},
		{Harness: "agy", Slug: "claude-opus-x-high", Name: "Claude Opus X (High)", Section: "main", Order: 2},
		{Harness: "opencode", Slug: "provider/deepseek-flash", Section: "main", Order: 0},
		{Harness: "opencode", Slug: "provider/deepseek-flash-fast", Section: "main", Order: 1},
	}
}

func TestResolveDefaultsToNativeHarnessAndHighEffort(t *testing.T) {
	entries := sampleEntries()
	prio := []string{"claude", "codex", "agy", "opencode"}

	// 1. Third-party model routes to opencode, avoids -fast unless requested.
	res, err := Resolve(entries, "", "deepseek flash", "", "high", prio)
	if err != nil {
		t.Fatalf("deepseek flash error: %v", err)
	}
	if res.Harness != "opencode" || res.Model != "provider/deepseek-flash" {
		t.Fatalf("got %+v", res)
	}

	// 2. Opus exists in both claude and agy -> defaults to native claude + effort=high.
	res, err = Resolve(entries, "", "opus", "", "high", prio)
	if err != nil {
		t.Fatalf("opus error: %v", err)
	}
	if res.Harness != "claude" || res.Model != "claude-opus-x" || res.Effort != "high" {
		t.Fatalf("got %+v", res)
	}

	// 3. Explicit --harness overrides native routing (opus in agy -> embeds -high).
	res, err = Resolve(entries, "agy", "opus", "", "high", prio)
	if err != nil {
		t.Fatalf("opus in agy error: %v", err)
	}
	if res.Harness != "agy" || res.Model != "claude-opus-x-high" {
		t.Fatalf("got %+v", res)
	}

	// 4. Fable routes to native claude with default high effort.
	res, err = Resolve(entries, "", "fable", "", "high", prio)
	if err != nil {
		t.Fatalf("fable error: %v", err)
	}
	if res.Harness != "claude" || res.Model != "claude-fable-x" || res.Effort != "high" {
		t.Fatalf("got %+v", res)
	}

	// 5. Gemini defaults to agy and prefers -high variant when no effort specified.
	res, err = Resolve(entries, "", "gemini pro", "", "high", prio)
	if err != nil {
		t.Fatalf("gemini error: %v", err)
	}
	if res.Harness != "agy" || res.Model != "gemini-pro-high" {
		t.Fatalf("got %+v", res)
	}
}
