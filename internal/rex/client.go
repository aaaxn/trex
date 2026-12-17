package rex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Client wraps the local `rex` CLI and server control API.
type Client struct {
	Binary string
	Server string // optional -S host label or ssh://... address
}

// NewClient returns a Client targeting the local Rex server (or remote if server != "").
func NewClient(server string) *Client {
	bin := os.Getenv("REX_BIN")
	if bin == "" {
		bin = "rex"
	}
	return &Client{Binary: bin, Server: strings.TrimSpace(server)}
}

// WhoAmI is the subset of `rex whoami --json` used by trex.
type WhoAmI struct {
	SessionID string `json:"session_id"`
	WindowID  string `json:"window_id"`
	BlockID   string `json:"block_id"`
	Version   string `json:"rex_version"`
}

// SessionInfo represents one entry from `rex ls --json`.
type SessionInfo struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

// SpawnOptions configures creating a new terminal block in Rex.
type SpawnOptions struct {
	SessionID  string
	AnchorID   string // required when Layout == "split"
	Layout     string // "window" | "split" | "detached"
	SplitSide  string // "right" | "left" | "above" | "below" (for split)
	Label      string
	Cwd        string
	Command    []string
	Env        map[string]any
	Focus      bool
	KeepOpen   bool
	DirectExec bool // sets shell: "none" when true
}

// SpawnResult contains the Rex resource IDs created by SpawnBlock.
type SpawnResult struct {
	SessionID string
	WindowID  string
	BlockID   string
}

// ProgramStatusRecord mirrors `com.superlogical.terminal.program_status`.
type ProgramStatusRecord struct {
	ID        string `json:"id,omitempty"`
	App       string `json:"app,omitempty"`
	State     string `json:"state"`
	Kind      string `json:"kind,omitempty"`
	Title     string `json:"title,omitempty"`
	Msg       string `json:"msg,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// ProcessInfo mirrors `com.superlogical.terminal.process`.
type ProcessInfo struct {
	Exited   bool `json:"exited,omitempty"`
	LastExit *struct {
		Code  *int   `json:"exit_code,omitempty"`
		Error string `json:"error,omitempty"`
	} `json:"last_exit,omitempty"`
	Foreground *struct {
		PID  int    `json:"pid"`
		Name string `json:"name"`
		Cwd  string `json:"cwd"`
	} `json:"foreground,omitempty"`
}

// EventLine is a parsed line from `rex events --json`.
type EventLine struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func (c *Client) baseArgs(extra ...string) []string {
	var args []string
	if c.Server != "" {
		args = append(args, "-S", c.Server)
	}
	return append(args, extra...)
}

func (c *Client) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Binary, c.baseArgs(args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("rex %s failed: %w (%s)", strings.Join(args, " "), err, msg)
	}
	return stdout.Bytes(), nil
}

// WhoAmI returns the current Rex session/window/block context.
func (c *Client) WhoAmI(ctx context.Context) (*WhoAmI, error) {
	out, err := c.run(ctx, nil, "whoami", "--json")
	if err != nil {
		return nil, err
	}
	var info WhoAmI
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("parse whoami: %w", err)
	}
	return &info, nil
}

// ListSessions returns active sessions on the target Rex server.
func (c *Client) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	out, err := c.run(ctx, nil, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse ls: %w", err)
	}
	return resp.Sessions, nil
}

// FindSessionByLabel returns the session_id of an existing session matching label (case-insensitive) or ID.
func (c *Client) FindSessionByLabel(ctx context.Context, nameOrID string) (SessionInfo, bool, error) {
	sessions, err := c.ListSessions(ctx)
	if err != nil {
		return SessionInfo{}, false, err
	}
	q := strings.ToLower(strings.TrimSpace(nameOrID))
	for _, s := range sessions {
		if strings.ToLower(strings.TrimSpace(s.Label)) == q || s.SessionID == nameOrID {
			return s, true, nil
		}
	}
	return SessionInfo{}, false, nil
}

// CreateSessionWithBlock creates a brand-new named Rex session whose first window
// directly runs the requested terminal block (leaving no empty leftover shell tab).
func (c *Client) CreateSessionWithBlock(ctx context.Context, sessionLabel string, opts SpawnOptions) (*SpawnResult, error) {
	termOpts := map[string]any{
		"command": opts.Command,
		"cwd":     opts.Cwd,
		"exit": map[string]any{
			"on_completion": !opts.KeepOpen,
		},
	}
	if opts.DirectExec {
		termOpts["shell"] = "none"
	}
	if len(opts.Env) > 0 {
		termOpts["env"] = opts.Env
	}

	payload := map[string]any{
		"label": sessionLabel,
		"initial_windows": []any{
			map[string]any{
				"window_label": opts.Label,
				"layout": map[string]any{
					"block": map[string]any{
						"flavor":  "com.superlogical.terminal.shell",
						"label":   opts.Label,
						"options": termOpts,
					},
				},
			},
		},
	}
	out, err := c.APICall(ctx, "", "session.create", payload)
	if err != nil {
		return nil, err
	}
	var resp struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse session.create: %w", err)
	}
	res := &SpawnResult{SessionID: resp.SessionID}
	if len(resp.InitialWindows) > 0 {
		res.WindowID = resp.InitialWindows[0].WindowID
		if len(resp.InitialWindows[0].BlockIDs) > 0 {
			res.BlockID = resp.InitialWindows[0].BlockIDs[0]
		}
	}
	return res, nil
}

// DestroySession closes and destroys an entire Rex session and all its tabs/blocks.
func (c *Client) DestroySession(ctx context.Context, sessionID string) error {
	_, err := c.APICall(ctx, sessionID, "session.destroy", map[string]any{
		"session_id": sessionID,
	})
	return err
}

// ResolveSession returns an explicit session ID, the current session from REX_BLOCK / whoami,
// or the first live session (creating one if none exist).
func (c *Client) ResolveSession(ctx context.Context, explicit string) (string, string, error) {
	if explicit != "" {
		return explicit, "", nil
	}
	if c.Server == "" {
		if info, err := c.WhoAmI(ctx); err == nil && info.SessionID != "" {
			return info.SessionID, info.BlockID, nil
		}
	}
	sessions, err := c.ListSessions(ctx)
	if err == nil && len(sessions) > 0 {
		return sessions[0].SessionID, "", nil
	}
	out, err := c.run(ctx, nil, "new", "trex", "--json")
	if err != nil {
		return "", "", fmt.Errorf("resolve/create rex session: %w", err)
	}
	var created struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(out, &created); err != nil {
		return "", "", err
	}
	return created.SessionID, "", nil
}

// APICall invokes a Rex server API method with a JSON payload over stdin.
func (c *Client) APICall(ctx context.Context, sessionID, method string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	args := []string{"api", "call"}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	args = append(args, method, "-")
	return c.run(ctx, body, args...)
}

// SpawnBlock creates a terminal block via Rex's typed Server API (supports window, split, or detached).
func (c *Client) SpawnBlock(ctx context.Context, opts SpawnOptions) (*SpawnResult, error) {
	termOpts := map[string]any{
		"command": opts.Command,
		"cwd":     opts.Cwd,
		"exit": map[string]any{
			"on_completion": !opts.KeepOpen,
		},
	}
	if opts.DirectExec {
		termOpts["shell"] = "none"
	}
	if len(opts.Env) > 0 {
		termOpts["env"] = opts.Env
	}

	layoutNode := map[string]any{
		"block": map[string]any{
			"flavor":  "com.superlogical.terminal.shell",
			"label":   opts.Label,
			"options": termOpts,
		},
	}

	switch opts.Layout {
	case "detached":
		payload := map[string]any{
			"session_id": opts.SessionID,
			"flavor":     "com.superlogical.terminal.shell",
			"label":      opts.Label,
			"options":    termOpts,
		}
		out, err := c.APICall(ctx, opts.SessionID, "session.new_block", payload)
		if err != nil {
			return nil, err
		}
		var resp struct {
			BlockID string `json:"block_id"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return nil, fmt.Errorf("parse session.new_block: %w", err)
		}
		return &SpawnResult{SessionID: opts.SessionID, BlockID: resp.BlockID}, nil

	case "split":
		dir, side := splitDirectionAndSide(opts.SplitSide)
		payload := map[string]any{
			"session_id": opts.SessionID,
			"direction":  dir,
			"side":       side,
			"focus":      opts.Focus,
			"layout":     layoutNode,
		}
		if opts.AnchorID != "" {
			payload["anchor_id"] = opts.AnchorID
		}
		out, err := c.APICall(ctx, opts.SessionID, "session.new_split", payload)
		if err != nil {
			return nil, err
		}
		var resp struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return nil, fmt.Errorf("parse session.new_split: %w", err)
		}
		var blockID string
		if len(resp.BlockIDs) > 0 {
			blockID = resp.BlockIDs[0]
		}
		return &SpawnResult{SessionID: opts.SessionID, WindowID: resp.WindowID, BlockID: blockID}, nil

	default: // "window"
		payload := map[string]any{
			"session_id":   opts.SessionID,
			"window_label": opts.Label,
			"focus":        opts.Focus,
			"layout":       layoutNode,
		}
		out, err := c.APICall(ctx, opts.SessionID, "session.new_window", payload)
		if err != nil {
			return nil, err
		}
		var resp struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		}
		if err := json.Unmarshal(out, &resp); err != nil {
			return nil, fmt.Errorf("parse session.new_window: %w", err)
		}
		var blockID string
		if len(resp.BlockIDs) > 0 {
			blockID = resp.BlockIDs[0]
		}
		return &SpawnResult{SessionID: opts.SessionID, WindowID: resp.WindowID, BlockID: blockID}, nil
	}
}

func splitDirectionAndSide(side string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(side)) {
	case "left":
		return "horizontal", "before"
	case "above", "up", "top":
		return "vertical", "before"
	case "below", "down", "bottom":
		return "vertical", "after"
	default: // "right"
		return "horizontal", "after"
	}
}

// SendText types text into a Rex terminal block and optionally presses Enter.
func (c *Client) SendText(ctx context.Context, sessionID, blockID, text string, pressEnter bool) error {
	args := []string{"send", "-b", blockID}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	args = append(args, text)
	if _, err := c.run(ctx, nil, args...); err != nil {
		return err
	}
	if pressEnter {
		return c.SendKeys(ctx, sessionID, blockID, "enter")
	}
	return nil
}

// SendKeys sends key presses (e.g. "enter", "ctrl+c") to a Rex block.
func (c *Client) SendKeys(ctx context.Context, sessionID, blockID string, keys ...string) error {
	args := []string{"send-key", "-b", blockID}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	args = append(args, keys...)
	_, err := c.run(ctx, nil, args...)
	return err
}

// Capture reads plain text screen/scrollback from a Rex terminal block.
func (c *Client) Capture(ctx context.Context, sessionID, blockID string) (string, error) {
	args := []string{"capture", "-b", blockID, "--trim", "--unwrap"}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	out, err := c.run(ctx, nil, args...)
	return string(out), err
}

// CloseBlock terminates and closes a Rex block.
func (c *Client) CloseBlock(ctx context.Context, sessionID, blockID string) error {
	args := []string{"block", "close", blockID}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	_, err := c.run(ctx, nil, args...)
	return err
}

// FocusBlock focuses a block and its window.
func (c *Client) FocusBlock(ctx context.Context, sessionID, blockID string) error {
	_, err := c.APICall(ctx, sessionID, "session.focus_block", map[string]any{
		"session_id": sessionID,
		"block_id":   blockID,
	})
	return err
}

// ProgramStatus queries OSC 7501 records currently stored on a terminal block.
func (c *Client) ProgramStatus(ctx context.Context, sessionID, blockID string) ([]ProgramStatusRecord, error) {
	out, err := c.APICall(ctx, sessionID, "com.superlogical.terminal.program_status", map[string]any{
		"session_id": sessionID,
		"block_id":   blockID,
		"args":       map[string]any{},
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Records []ProgramStatusRecord `json:"records"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	return resp.Records, nil
}

// ProcessState queries running process / exit status of a terminal block.
func (c *Client) ProcessState(ctx context.Context, sessionID, blockID string) (*ProcessInfo, error) {
	out, err := c.APICall(ctx, sessionID, "com.superlogical.terminal.process", map[string]any{
		"session_id": sessionID,
		"block_id":   blockID,
		"args":       map[string]any{},
	})
	if err != nil {
		return nil, err
	}
	var info ProcessInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// StreamEvents streams newline-delimited JSON events from `rex events --json` until ctx cancels.
func (c *Client) StreamEvents(ctx context.Context, sessionID string, onEvent func(EventLine)) error {
	args := []string{"events", "--json"}
	if sessionID != "" {
		args = append(args, "-s", sessionID)
	}
	cmd := exec.CommandContext(ctx, c.Binary, c.baseArgs(args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev EventLine
		if err := json.Unmarshal(line, &ev); err == nil {
			onEvent(ev)
		}
	}
	return cmd.Wait()
}
