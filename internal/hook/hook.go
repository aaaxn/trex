package hook

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aaaxn/trex/internal/rex"
	"github.com/aaaxn/trex/internal/store"
	"github.com/aaaxn/trex/internal/worktree"
)

const maxSummaryChars = 6000

// Options configures a single fast `trex hook` invocation.
type Options struct {
	Harness string
	Event   string // start | stop | blocked | end
	Stdin   io.Reader
	TTY     io.Writer // optional override for OSC 7501 output (defaults to /dev/tty)
	Store   *store.Store
}

// Handle processes a harness lifecycle hook in a few milliseconds.
// If TREX_WORKER_ID is unset (normal user session), it is a no-op.
func Handle(opts Options) error {
	workerID := strings.TrimSpace(os.Getenv("TREX_WORKER_ID"))
	if workerID == "" {
		// Drain stdin quickly if piped, then exit cleanly without touching anything.
		if opts.Stdin != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(opts.Stdin, 1<<20))
		}
		return nil
	}

	var raw []byte
	if opts.Stdin != nil {
		raw, _ = io.ReadAll(io.LimitReader(opts.Stdin, 2<<20))
	}
	payload := parsePayload(raw)

	event := normalizeEvent(opts.Event, payload.HookEventName)
	appName := opts.Harness
	if appName == "" {
		appName = "trex"
	}

	tty := opts.TTY
	var ttyFile *os.File
	if tty == nil {
		if f, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
			ttyFile = f
			tty = f
			defer ttyFile.Close()
		}
	}

	var updated *store.Worker
	var err error

	switch event {
	case "start":
		if tty != nil {
			_ = rex.EmitOSC7501(tty, rex.StatusReport{
				State: rex.StateWorking,
				App:   appName,
				Title: workerID,
				Msg:   "Working",
			})
		}
		updated, err = opts.Store.Update(workerID, func(w *store.Worker) {
			w.Status = store.StatusRunning
			w.StatusMessage = "working"
			if payload.SessionID != "" {
				w.NativeSessionID = payload.SessionID
			}
		})

	case "blocked":
		msg := payload.Message
		if msg == "" {
			msg = "Waiting for input"
		}
		if tty != nil {
			_ = rex.EmitOSC7501(tty, rex.StatusReport{
				State: rex.StateBlocked,
				Kind:  "permission",
				App:   appName,
				Title: workerID,
				Msg:   msg,
			})
		}
		updated, err = opts.Store.Update(workerID, func(w *store.Worker) {
			w.Status = store.StatusBlocked
			w.StatusMessage = msg
			if payload.SessionID != "" {
				w.NativeSessionID = payload.SessionID
			}
		})

	case "stop":
		summary := payload.LastMessage
		if summary == "" && payload.TranscriptPath != "" {
			summary = ExtractLastAssistantMessage(payload.TranscriptPath)
		}
		summary = truncateText(strings.TrimSpace(summary), maxSummaryChars)

		if tty != nil {
			_ = rex.EmitOSC7501(tty, rex.StatusReport{
				State: rex.StateDone,
				App:   appName,
				Title: workerID,
				Msg:   firstLine(summary, "Turn complete"),
			})
		}
		updated, err = opts.Store.Update(workerID, func(w *store.Worker) {
			w.TurnCount++
			w.Status = store.StatusIdle
			w.StatusMessage = "turn complete"
			if payload.SessionID != "" {
				w.NativeSessionID = payload.SessionID
			}
			diffStat, files := worktree.DiffSummary(w.Cwd)
			w.Result = &store.WorkerResult{
				Turn:           w.TurnCount,
				Summary:        summary,
				DiffStat:       diffStat,
				FilesChanged:   files,
				TranscriptPath: payload.TranscriptPath,
				UpdatedAt:      time.Now().UTC(),
			}
		})

		if err == nil && updated != nil && os.Getenv("TREX_PUSH_WAKE") == "1" {
			maybePushWakeParent(updated)
		}

	case "end":
		if tty != nil {
			_ = rex.EmitOSC7501(tty, rex.StatusReport{
				State: rex.StateDone,
				App:   appName,
				Title: workerID,
				Msg:   "Session ended",
			})
		}
		updated, err = opts.Store.Update(workerID, func(w *store.Worker) {
			if w.Status != store.StatusError {
				w.Status = store.StatusDone
			}
			w.StatusMessage = "session ended"
		})
	}

	_ = updated
	return err
}

func maybePushWakeParent(w *store.Worker) {
	if w.ParentBlockID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	client := rex.NewClient(w.Server)
	// Only push if parent is idle (or has no active working OSC 7501 record) so we don't clobber typing.
	if recs, err := client.ProgramStatus(ctx, w.ParentSessionID, w.ParentBlockID); err == nil {
		for _, r := range recs {
			if r.State == "working" {
				return
			}
		}
	}
	note := fmt.Sprintf("[trex] worker %s (%s) finished turn %d. Run: trex read %s", w.ID, w.Harness, w.TurnCount, w.ID)
	_ = client.SendText(ctx, w.ParentSessionID, w.ParentBlockID, note, true)
}

type hookPayload struct {
	HookEventName  string
	SessionID      string
	TranscriptPath string
	LastMessage    string
	Message        string
}

func parsePayload(raw []byte) hookPayload {
	var p hookPayload
	if len(strings.TrimSpace(string(raw))) == 0 {
		return p
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return p
	}
	p.HookEventName = firstString(m, "hook_event_name", "event", "hookEventName")
	p.SessionID = firstString(m, "session_id", "sessionId", "conversation_id", "conversationId", "thread_id")
	p.TranscriptPath = firstString(m, "transcript_path", "transcriptPath", "rollout_path")
	p.LastMessage = firstString(m, "last_assistant_message", "lastAssistantMessage", "assistant_message", "response", "result")
	p.Message = firstString(m, "message", "reason", "prompt")
	return p
}

func normalizeEvent(flagEvent, payloadEvent string) string {
	raw := strings.ToLower(strings.TrimSpace(flagEvent))
	if raw == "" {
		raw = strings.ToLower(strings.TrimSpace(payloadEvent))
	}
	switch raw {
	case "start", "sessionstart", "preinvocation", "userpromptsubmit", "working":
		return "start"
	case "stop", "postinvocation", "done", "idle", "subagentstop":
		return "stop"
	case "blocked", "permissionrequest", "notification":
		return "blocked"
	case "end", "sessionend":
		return "end"
	default:
		return "stop"
	}
}

// ExtractLastAssistantMessage reads a JSONL transcript (Claude, Codex, or Antigravity format)
// and returns the final assistant text message cleanly, avoiding terminal scraping.
func ExtractLastAssistantMessage(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var last string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		if text := extractAssistantText(obj); text != "" {
			last = text
		}
	}
	return strings.TrimSpace(last)
}

func extractAssistantText(obj map[string]any) string {
	// Format 1: Claude Code JSONL { "type": "assistant", "message": { "role": "assistant", "content": [...] } }
	if msg, ok := obj["message"].(map[string]any); ok {
		if role, _ := msg["role"].(string); role == "assistant" {
			if txt := extractContent(msg["content"]); txt != "" {
				return txt
			}
		}
	}
	// Format 2: Direct role/content { "role": "assistant", "content": ... }
	if role, _ := obj["role"].(string); role == "assistant" {
		if txt := extractContent(obj["content"]); txt != "" {
			return txt
		}
		if txt := firstString(obj, "text", "response"); txt != "" {
			return txt
		}
	}
	// Format 3: Codex rollout JSONL { "type": "response_item", "payload": { "type": "message", "role": "assistant", "content": [...] } }
	if payload, ok := obj["payload"].(map[string]any); ok {
		if role, _ := payload["role"].(string); role == "assistant" {
			if txt := extractContent(payload["content"]); txt != "" {
				return txt
			}
		}
		if txt := firstString(payload, "message", "text"); txt != "" && strings.Contains(strings.ToLower(firstString(payload, "type")), "agent_message") {
			return txt
		}
	}
	// Format 4: Antigravity CLI transcript JSONL { "type": "PLANNER_RESPONSE", "content": "..." }
	if typ, _ := obj["type"].(string); typ == "PLANNER_RESPONSE" {
		if txt := extractContent(obj["content"]); txt != "" {
			return txt
		}
	}
	return ""
}

func extractContent(v any) string {
	switch c := v.(type) {
	case string:
		return strings.TrimSpace(c)
	case []any:
		var parts []string
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			if typ == "text" || typ == "output_text" || typ == "" {
				if t, ok := m["text"].(string); ok && strings.TrimSpace(t) != "" {
					parts = append(parts, strings.TrimSpace(t))
				}
			} else if typ == "tool_use" {
				if name, _ := m["name"].(string); name == "StructuredOutput" {
					if inp, ok := m["input"]; ok && inp != nil {
						if b, err := json.Marshal(inp); err == nil {
							parts = append(parts, string(b))
						}
					}
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncateText(s, 140)
}

func truncateText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n...[truncated]"
}
