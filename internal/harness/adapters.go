package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Spec defines the requested harness execution parameters.
type Spec struct {
	Harness         string
	Model           string
	Effort          string
	Mode            string // "interactive" | "oneshot"
	Yolo            bool
	Cwd             string
	Prompt          string
	OutputFile      string // used by oneshot mode (e.g. codex -o)
	JSONSchemaFile  string // optional structured output schema for oneshot
	NativeSessionID string // optional resume session ID
}

// CommandPlan is the resolved executable command to run inside a Rex block.
type CommandPlan struct {
	Harness string
	Command []string
	// UseShell runs via login shell when needed (e.g. redirecting oneshot JSON stdout to OutputFile).
	UseShell bool
}

// Supported returns the list of built-in harness names.
func Supported() []string {
	return []string{"codex", "claude", "agy", "opencode", "shell"}
}

// Normalize canonicalizes harness aliases.
func Normalize(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "codex", "openai":
		return "codex"
	case "claude", "claude-code", "claudecode":
		return "claude"
	case "agy", "antigravity", "gemini":
		return "agy"
	case "opencode":
		return "opencode"
	case "shell", "sh", "bash", "cmd":
		return "shell"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

// ResolveBinary looks up a harness executable on PATH plus common user bin dirs
// so Rex server blocks find user-installed CLIs reliably.
func ResolveBinary(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".local", "bin", name),
		filepath.Join(home, ".npm-global", "bin", name),
		filepath.Join(home, ".bun", "bin", name),
		filepath.Join(home, ".cargo", "bin", name),
		filepath.Join("/opt/homebrew/bin", name),
		filepath.Join("/home/linuxbrew/.linuxbrew/bin", name),
		filepath.Join("/usr/local/bin", name),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return c
		}
	}
	return name
}

// BuildCommand translates a uniform Spec into the exact CLI invocation for the target harness.
func BuildCommand(spec Spec) (*CommandPlan, error) {
	h := Normalize(spec.Harness)
	mode := spec.Mode
	if mode == "" {
		mode = "interactive"
	}

	switch h {
	case "codex":
		return buildCodex(spec, mode), nil
	case "claude":
		return buildClaude(spec, mode), nil
	case "agy":
		return buildAgy(spec, mode), nil
	case "opencode":
		return buildOpenCode(spec, mode), nil
	case "shell":
		if strings.TrimSpace(spec.Prompt) == "" {
			return nil, fmt.Errorf("shell harness requires a command prompt")
		}
		return &CommandPlan{
			Harness: "shell",
			Command: []string{"/bin/sh", "-lc", spec.Prompt},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported harness %q (supported: %s)", spec.Harness, strings.Join(Supported(), ", "))
	}
}

// BuildResumeCommand returns an interactive TUI resume command for human takeover.
func BuildResumeCommand(h, nativeSessionID string, yolo bool) ([]string, error) {
	h = Normalize(h)
	switch h {
	case "codex":
		bin := ResolveBinary("codex")
		args := []string{bin}
		if yolo {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust")
		}
		args = append(args, "resume")
		if nativeSessionID != "" {
			args = append(args, nativeSessionID)
		} else {
			args = append(args, "--last")
		}
		return args, nil
	case "claude":
		bin := ResolveBinary("claude")
		args := []string{bin}
		if yolo {
			args = append(args, "--dangerously-skip-permissions")
		}
		if nativeSessionID != "" {
			args = append(args, "--resume", nativeSessionID)
		} else {
			args = append(args, "--continue")
		}
		return args, nil
	case "agy":
		bin := ResolveBinary("agy")
		args := []string{bin}
		if yolo {
			args = append(args, "--dangerously-skip-permissions")
		}
		if nativeSessionID != "" {
			args = append(args, "--resume", nativeSessionID)
		} else {
			args = append(args, "--continue")
		}
		return args, nil
	case "opencode":
		bin := ResolveBinary("opencode")
		args := []string{bin}
		if yolo {
			args = append(args, "--auto")
		}
		if nativeSessionID != "" {
			args = append(args, "--session", nativeSessionID)
		} else {
			args = append(args, "--continue")
		}
		return args, nil
	default:
		return nil, fmt.Errorf("resume is not configured for harness %q", h)
	}
}

func buildCodex(spec Spec, mode string) *CommandPlan {
	bin := ResolveBinary("codex")
	if mode == "oneshot" {
		args := []string{bin, "exec"}
		if spec.Model != "" {
			args = append(args, "-m", spec.Model)
		}
		if spec.Effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+spec.Effort)
		}
		if spec.Yolo {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--trust")
		}
		if spec.Cwd != "" {
			args = append(args, "-C", spec.Cwd)
		}
		if spec.OutputFile != "" {
			args = append(args, "-o", spec.OutputFile)
		}
		if spec.JSONSchemaFile != "" {
			args = append(args, "--output-schema", spec.JSONSchemaFile)
		}
		if spec.NativeSessionID != "" {
			args = append(args, "resume", spec.NativeSessionID)
		}
		if spec.Prompt != "" {
			args = append(args, spec.Prompt)
		}
		return &CommandPlan{Harness: "codex", Command: args}
	}

	// Mode 1: Interactive TUI
	args := []string{bin}
	if spec.Model != "" {
		args = append(args, "-m", spec.Model)
	}
	if spec.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+spec.Effort)
	}
	if spec.Yolo {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust")
	}
	if spec.Cwd != "" {
		args = append(args, "-C", spec.Cwd)
	}
	if spec.NativeSessionID != "" {
		args = append(args, "resume", spec.NativeSessionID)
	}
	if spec.Prompt != "" {
		args = append(args, spec.Prompt)
	}
	return &CommandPlan{Harness: "codex", Command: args}
}

func buildClaude(spec Spec, mode string) *CommandPlan {
	bin := ResolveBinary("claude")
	args := []string{bin}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.Effort != "" {
		args = append(args, "--effort", spec.Effort)
	}
	if spec.Yolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	if spec.NativeSessionID != "" {
		args = append(args, "--resume", spec.NativeSessionID)
	}
	if mode == "oneshot" {
		args = append(args, "-p", "--output-format", "json")
		if spec.JSONSchemaFile != "" {
			if rawSchema, err := os.ReadFile(spec.JSONSchemaFile); err == nil {
				args = append(args, "--json-schema", strings.TrimSpace(string(rawSchema)))
			} else {
				args = append(args, "--json-schema", spec.JSONSchemaFile)
			}
		}
		if spec.Prompt != "" {
			args = append(args, spec.Prompt)
		}
		if spec.OutputFile != "" {
			return wrapTeeOutput("claude", args, spec.OutputFile)
		}
		return &CommandPlan{Harness: "claude", Command: args}
	}

	// Mode 1: Interactive TUI
	if spec.Prompt != "" {
		args = append(args, spec.Prompt)
	}
	return &CommandPlan{Harness: "claude", Command: args}
}

func buildAgy(spec Spec, mode string) *CommandPlan {
	bin := ResolveBinary("agy")
	args := []string{bin}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.Effort != "" {
		args = append(args, "--effort", spec.Effort)
	}
	if spec.Yolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	if spec.NativeSessionID != "" {
		args = append(args, "--resume", spec.NativeSessionID)
	}
	if mode == "oneshot" {
		args = append(args, "--output-format", "json")
		if spec.JSONSchemaFile != "" {
			args = append(args, "--json-schema", spec.JSONSchemaFile)
		}
		if spec.Prompt != "" {
			args = append(args, "--print", spec.Prompt)
		} else {
			args = append(args, "--print")
		}
		if spec.OutputFile != "" {
			return wrapTeeOutput("agy", args, spec.OutputFile)
		}
		return &CommandPlan{Harness: "agy", Command: args}
	}

	// Mode 1: Interactive TUI (agy uses -i/--prompt-interactive for initial prompt)
	if spec.Prompt != "" {
		args = append(args, "-i", spec.Prompt)
	}
	return &CommandPlan{Harness: "agy", Command: args}
}

func buildOpenCode(spec Spec, mode string) *CommandPlan {
	bin := ResolveBinary("opencode")
	// Root `opencode` does not accept --model or Stop hooks; `opencode run --format json`
	// supports --model, --auto, --session resume, and clean NDJSON output.
	args := []string{bin, "run", "--format", "json"}
	if spec.Yolo {
		args = append(args, "--auto")
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.NativeSessionID != "" {
		args = append(args, "--session", spec.NativeSessionID)
	}
	if spec.Prompt != "" {
		args = append(args, spec.Prompt)
	}
	if spec.OutputFile != "" {
		return wrapTeeOutput("opencode", args, spec.OutputFile)
	}
	return &CommandPlan{Harness: "opencode", Command: args}
}

// wrapTeeOutput runs cmd via /bin/sh so stdout is both visible in the Rex pane
// and captured cleanly into outputFile while preserving the child's exit code.
func wrapTeeOutput(h string, cmdArgs []string, outputFile string) *CommandPlan {
	var quoted []string
	for _, a := range cmdArgs {
		quoted = append(quoted, shellQuote(a))
	}
	script := fmt.Sprintf(
		"set -o pipefail 2>/dev/null || true; %s | tee %s",
		strings.Join(quoted, " "),
		shellQuote(outputFile),
	)
	return &CommandPlan{
		Harness:  h,
		Command:  []string{"/bin/bash", "-c", script},
		UseShell: true,
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ParseOneshotOutput extracts clean assistant text and optional native session ID
// from single-JSON, NDJSON (e.g. opencode run --format json), or plain text output.
func ParseOneshotOutput(harnessName string, raw []byte) (summary string, sessionID string) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", ""
	}
	// 1. Try single JSON object (claude -p --output-format json, agy -p --output-format json).
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
		for _, k := range []string{"session_id", "sessionId", "sessionID", "conversation_id", "conversationId", "thread_id"} {
			if v, ok := obj[k].(string); ok && v != "" {
				sessionID = v
				break
			}
		}
		if so, ok := obj["structured_output"]; ok && so != nil {
			if b, err := json.Marshal(so); err == nil {
				return string(b), sessionID
			}
		}
		for _, k := range []string{"result", "response", "text", "message", "output", "content"} {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v), sessionID
			}
		}
	}

	// 2. Try NDJSON event stream (e.g. opencode run --format json).
	var textParts []string
	parsedAnyJSON := false
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		parsedAnyJSON = true
		if sessionID == "" {
			for _, k := range []string{"sessionID", "session_id", "sessionId", "conversation_id"} {
				if v, ok := ev[k].(string); ok && v != "" {
					sessionID = v
					break
				}
			}
		}
		if part, ok := ev["part"].(map[string]any); ok {
			if sessionID == "" {
				if v, ok := part["sessionID"].(string); ok && v != "" {
					sessionID = v
				}
			}
			if pt, _ := part["type"].(string); pt == "text" {
				if txt, ok := part["text"].(string); ok && strings.TrimSpace(txt) != "" {
					textParts = append(textParts, strings.TrimSpace(txt))
				}
			}
		}
	}
	if parsedAnyJSON && len(textParts) > 0 {
		return strings.Join(textParts, "\n"), sessionID
	}
	return trimmed, sessionID
}
