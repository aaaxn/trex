package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Options controls installing or removing trex skills and harness hooks.
type Options struct {
	HomeDir    string
	BinaryPath string
	DryRun     bool
}

// Change describes one file or hook updated by Install.
type Change struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Action string `json:"action"` // created | updated | unchanged | skipped
}

// Install writes the trex skill and non-destructively merges hooks into
// Claude Code, Codex, and Antigravity CLI hook config files.
func Install(opts Options) ([]Change, error) {
	if opts.HomeDir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		opts.HomeDir = h
	}
	if opts.BinaryPath == "" {
		exe, err := os.Executable()
		if err == nil {
			opts.BinaryPath = exe
		} else {
			opts.BinaryPath = "trex"
		}
	}

	var changes []Change

	// 1. Skills: ~/.claude/skills/trex/SKILL.md and ~/.agents/skills/trex/SKILL.md
	for _, skillTarget := range []struct {
		name string
		path string
	}{
		{"claude-skill", filepath.Join(opts.HomeDir, ".claude", "skills", "trex", "SKILL.md")},
		{"agents-skill", filepath.Join(opts.HomeDir, ".agents", "skills", "trex", "SKILL.md")},
	} {
		act, err := writeFileIdempotent(skillTarget.path, []byte(SkillMarkdown), opts.DryRun)
		if err != nil {
			return changes, err
		}
		changes = append(changes, Change{Target: skillTarget.name, Path: skillTarget.path, Action: act})
	}

	// 2. Claude Code hooks (~/.claude/settings.json)
	claudePath := filepath.Join(opts.HomeDir, ".claude", "settings.json")
	if act, err := mergeClaudeHooks(claudePath, opts.BinaryPath, opts.DryRun); err != nil {
		return changes, err
	} else {
		changes = append(changes, Change{Target: "claude-hooks", Path: claudePath, Action: act})
	}

	// 3. Codex hooks (~/.codex/hooks.json)
	codexPath := filepath.Join(opts.HomeDir, ".codex", "hooks.json")
	if act, err := mergeCodexHooks(codexPath, opts.BinaryPath, opts.DryRun); err != nil {
		return changes, err
	} else {
		changes = append(changes, Change{Target: "codex-hooks", Path: codexPath, Action: act})
	}

	// 4. Antigravity CLI hooks (~/.gemini/config/hooks.json)
	agyPath := filepath.Join(opts.HomeDir, ".gemini", "config", "hooks.json")
	if act, err := mergeAgyHooks(agyPath, opts.BinaryPath, opts.DryRun); err != nil {
		return changes, err
	} else {
		changes = append(changes, Change{Target: "agy-hooks", Path: agyPath, Action: act})
	}

	return changes, nil
}

func writeFileIdempotent(path string, content []byte, dryRun bool) (string, error) {
	existing, err := os.ReadFile(path)
	if err == nil {
		if string(existing) == string(content) {
			return "unchanged", nil
		}
		if !dryRun {
			if err := os.WriteFile(path, content, 0o644); err != nil {
				return "", err
			}
		}
		return "updated", nil
	}
	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return "", err
		}
	}
	return "created", nil
}

func hookCmd(bin, harness, event string) string {
	return fmt.Sprintf("'%s' hook --harness %s --event %s", strings.ReplaceAll(bin, "'", `'\''`), harness, event)
}

func mergeClaudeHooks(path, bin string, dryRun bool) (string, error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return "", err
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}

	changed := false
	events := map[string]string{
		"SessionStart":      "start",
		"UserPromptSubmit":  "start",
		"PermissionRequest": "blocked",
		"Stop":              "stop",
		"SessionEnd":        "end",
	}
	for evName, bridgeEv := range events {
		cmd := hookCmd(bin, "claude", bridgeEv)
		arr, _ := hooks[evName].([]any)
		if !containsHookCommand(arr, "hook --harness claude --event "+bridgeEv) {
			arr = append(arr, map[string]any{
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": cmd,
						"async":   true,
					},
				},
			})
			hooks[evName] = arr
			changed = true
		}
	}
	root["hooks"] = hooks
	return saveJSONIfChanged(path, root, existed, changed, dryRun)
}

func mergeCodexHooks(path, bin string, dryRun bool) (string, error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return "", err
	}
	hooks, _ := root["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}

	changed := false
	events := map[string]string{
		"SessionStart":      "start",
		"UserPromptSubmit":  "start",
		"PermissionRequest": "blocked",
		"Stop":              "stop",
	}
	for evName, bridgeEv := range events {
		cmd := hookCmd(bin, "codex", bridgeEv)
		arr, _ := hooks[evName].([]any)
		// Strip any legacy flat trex entries lacking the {"hooks":[...]} wrapper.
		cleaned := make([]any, 0, len(arr))
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if _, hasInner := m["hooks"]; !hasInner {
					if c, _ := m["command"].(string); strings.Contains(c, "trex") {
						changed = true
						continue
					}
				}
			}
			cleaned = append(cleaned, item)
		}
		if !containsHookCommand(cleaned, "hook --harness codex --event "+bridgeEv) {
			cleaned = append(cleaned, map[string]any{
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": cmd,
						"timeout": 10,
					},
				},
			})
			changed = true
		}
		hooks[evName] = cleaned
	}
	root["hooks"] = hooks
	return saveJSONIfChanged(path, root, existed, changed, dryRun)
}

func mergeAgyHooks(path, bin string, dryRun bool) (string, error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return "", err
	}
	desired := map[string]any{
		"PreInvocation": []any{
			map[string]any{
				"type":    "command",
				"command": hookCmd(bin, "agy", "start"),
				"timeout": 10,
			},
		},
		"Stop": []any{
			map[string]any{
				"type":    "command",
				"command": hookCmd(bin, "agy", "stop"),
				"timeout": 10,
			},
		},
	}
	prevBytes, _ := json.Marshal(root["trex"])
	nextBytes, _ := json.Marshal(desired)
	changed := string(prevBytes) != string(nextBytes)
	root["trex"] = desired
	return saveJSONIfChanged(path, root, existed, changed, dryRun)
}

func containsHookCommand(arr []any, needle string) bool {
	b, _ := json.Marshal(arr)
	return strings.Contains(string(b), needle)
}

func loadJSONMap(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, false, nil
		}
		return nil, false, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return map[string]any{}, true, nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", path, err)
	}
	return m, true, nil
}

func saveJSONIfChanged(path string, root map[string]any, existed, changed, dryRun bool) (string, error) {
	if !changed {
		return "unchanged", nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	out = append(out, '\n')
	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		tmp := path + ".trex.tmp"
		if err := os.WriteFile(tmp, out, 0o644); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, path); err != nil {
			return "", err
		}
	}
	if existed {
		return "updated", nil
	}
	return "created", nil
}
