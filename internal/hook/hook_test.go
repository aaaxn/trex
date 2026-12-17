package hook

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aaaxn/trex/internal/store"
)

func TestHookStopExtractsTranscriptAndEmitsOSC7501(t *testing.T) {
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := &store.Worker{
		ID:      "codex-abc123",
		Harness: "codex",
		Mode:    "interactive",
		Status:  store.StatusRunning,
		Cwd:     dir,
	}
	if err := st.Save(w); err != nil {
		t.Fatal(err)
	}

	transcript := filepath.Join(dir, "rollout.jsonl")
	jsonl := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Implemented feature X and tests pass."}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TREX_WORKER_ID", w.ID)
	var tty bytes.Buffer
	err = Handle(Options{
		Harness: "codex",
		Event:   "stop",
		Stdin:   strings.NewReader(`{"session_id":"thread-99","transcript_path":"` + transcript + `"}`),
		TTY:     &tty,
		Store:   st,
	})
	if err != nil {
		t.Fatalf("Handle stop failed: %v", err)
	}

	got, err := st.Get(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.StatusIdle {
		t.Fatalf("status=%q want idle", got.Status)
	}
	if got.NativeSessionID != "thread-99" {
		t.Fatalf("native_session_id=%q want thread-99", got.NativeSessionID)
	}
	if got.Result == nil || got.Result.Summary != "Implemented feature X and tests pass." {
		t.Fatalf("unexpected result: %+v", got.Result)
	}
	if !strings.Contains(tty.String(), "\x1b]7501;state=done:") {
		t.Fatalf("expected OSC 7501 done sequence, got %q", tty.String())
	}
}

func TestHookNoOpOutsideWorker(t *testing.T) {
	dir := t.TempDir()
	st, _ := store.New(dir)
	t.Setenv("TREX_WORKER_ID", "")
	var tty bytes.Buffer
	if err := Handle(Options{Harness: "claude", Event: "stop", Stdin: strings.NewReader(`{}`), TTY: &tty, Store: st}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tty.Len() != 0 {
		t.Fatalf("expected no TTY output outside worker, got %q", tty.String())
	}
}

func TestExtractAgyPlannerResponse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript_full.jsonl")
	jsonl := `{"type":"USER_INPUT","content":"hello"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","thinking":"thinking...","tool_calls":[{"name":"run"}]}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"Final clean answer from Antigravity."}` + "\n"
	if err := os.WriteFile(path, []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ExtractLastAssistantMessage(path)
	if got != "Final clean answer from Antigravity." {
		t.Fatalf("got %q, want Final clean answer from Antigravity.", got)
	}
}
