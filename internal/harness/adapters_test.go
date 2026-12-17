package harness

import (
	"strings"
	"testing"
)

func TestBuildCommandCodexInteractiveYolo(t *testing.T) {
	plan, err := BuildCommand(Spec{
		Harness: "codex",
		Model:   "codex-test-model",
		Effort:  "high",
		Mode:    "interactive",
		Yolo:    true,
		Cwd:     "/tmp/repo",
		Prompt:  "fix tests",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(plan.Command, " ")
	for _, want := range []string{
		"-m codex-test-model",
		"-c model_reasoning_effort=high",
		"--dangerously-bypass-approvals-and-sandbox",
		"--dangerously-bypass-hook-trust",
		"-C /tmp/repo",
		"fix tests",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("codex command missing %q: %s", want, joined)
		}
	}
}

func TestBuildCommandAgyAndClaude(t *testing.T) {
	agyPlan, err := BuildCommand(Spec{
		Harness: "antigravity",
		Model:   "gemini-test-model",
		Effort:  "high",
		Mode:    "interactive",
		Yolo:    true,
		Prompt:  "hello",
	})
	if err != nil {
		t.Fatalf("agy error: %v", err)
	}
	joinedAgy := strings.Join(agyPlan.Command, " ")
	for _, want := range []string{"--model gemini-test-model", "--effort high", "--dangerously-skip-permissions", "-i hello"} {
		if !strings.Contains(joinedAgy, want) {
			t.Errorf("agy command missing %q: %s", want, joinedAgy)
		}
	}

	claudePlan, err := BuildCommand(Spec{
		Harness:    "claude",
		Model:      "opus",
		Effort:     "high",
		Mode:       "oneshot",
		Yolo:       true,
		Prompt:     "audit",
		OutputFile: "/tmp/out.json",
	})
	if err != nil {
		t.Fatalf("claude error: %v", err)
	}
	joinedClaude := strings.Join(claudePlan.Command, " ")
	for _, want := range []string{"'--model' 'opus'", "'--effort' 'high'", "'--dangerously-skip-permissions'", "'-p'", "'--output-format' 'json'", "'/tmp/out.json'"} {
		if !strings.Contains(joinedClaude, want) {
			t.Errorf("claude oneshot missing %q: %s", want, joinedClaude)
		}
	}
}

func TestParseOneshotOutput(t *testing.T) {
	raw := []byte(`{"session_id":"sess-123","result":"All 12 tests passed."}`)
	summary, sid := ParseOneshotOutput("claude", raw)
	if sid != "sess-123" {
		t.Fatalf("got session_id=%q want sess-123", sid)
	}
	if summary != "All 12 tests passed." {
		t.Fatalf("got summary=%q", summary)
	}
}
