package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aaaxn/trex/internal/catalog"
	"github.com/aaaxn/trex/internal/config"
	"github.com/aaaxn/trex/internal/harness"
	"github.com/aaaxn/trex/internal/rex"
	"github.com/aaaxn/trex/internal/store"
	"github.com/aaaxn/trex/internal/worktree"
)

// Bridge coordinates spawning, messaging, waiting, and reading cross-harness Rex workers.
type Bridge struct {
	Config config.Config
	Store  *store.Store
}

// New creates a Bridge using the configured state directory.
func New(cfg config.Config, st *store.Store) *Bridge {
	return &Bridge{Config: cfg, Store: st}
}

// SpawnRequest specifies a new cross-harness worker to launch inside Rex.
type SpawnRequest struct {
	Alias          string
	Harness        string
	Model          string
	Effort         string
	Mode           string // "interactive" (default) | "oneshot"
	Layout         string // "window" | "split" | "detached"
	SplitSide      string // "right" | "below" | "left" | "above"
	Label          string
	Cwd            string
	Prompt         string
	BriefFile      string
	JSONSchemaFile string
	Worktree       bool
	WorktreeBase   string
	Server         string // optional remote Rex host (-S)
	SessionID      string
	SessionName    string // find-or-create named Rex session (e.g. "research: llms")
	Focus          bool
	KeepOpen       bool
	Yolo           bool
	PushWake       bool
	AllowNested    bool // allow the spawned child to spawn nested sub-workers (bumps child max depth)
	MaxDepth       int  // optional explicit max depth (default 1: top-level can spawn workers, workers cannot spawn grandchildren)
}

// ReadEnvelope is the compact, token-efficient summary returned to a parent agent.
type ReadEnvelope struct {
	ID              string             `json:"id"`
	Label           string             `json:"label"`
	Harness         string             `json:"harness"`
	Model           string             `json:"model,omitempty"`
	Effort          string             `json:"effort,omitempty"`
	Mode            string             `json:"mode"`
	Status          store.WorkerStatus `json:"status"`
	StatusMessage   string             `json:"status_message,omitempty"`
	Turn            int                `json:"turn"`
	BlockID         string             `json:"block_id"`
	SessionID       string             `json:"session_id"`
	SessionLabel    string             `json:"session_label,omitempty"`
	NativeSessionID string             `json:"native_session_id,omitempty"`
	WorktreePath    string             `json:"worktree_path,omitempty"`
	Branch          string             `json:"branch,omitempty"`
	Summary         string             `json:"summary,omitempty"`
	OutputJSON      json.RawMessage    `json:"output_json,omitempty"`
	DiffStat        string             `json:"diff_stat,omitempty"`
	FilesChanged    []string           `json:"files_changed,omitempty"`
	ExitCode        *int               `json:"exit_code,omitempty"`
	TranscriptPath  string             `json:"transcript_path,omitempty"`
	OutputFile      string             `json:"output_file,omitempty"`
}

// SwarmTarget defines one worker slot in a deterministic multi-worker swarm.
type SwarmTarget struct {
	Label   string
	Harness string
	Model   string
	Effort  string
	Prompt  string
}

// SwarmRequest spawns N workers into one named Rex session, optionally waits, and cleans up.
type SwarmRequest struct {
	SessionName  string
	Targets      []SwarmTarget
	SharedBrief    string
	JSONSchemaFile string
	Mode           string
	Cwd          string
	Worktree     bool
	WorktreeBase string
	Server       string
	Yolo         bool
	AllowNested  bool
	Wait         bool
	Cleanup      bool
	Concurrency  int // 0 = unlimited (all workers run simultaneously); >0 caps live slots
	Timeout      time.Duration
}

// SwarmResult holds either live spawned workers (when Wait=false) or settled envelopes (when Wait=true).
type SwarmResult struct {
	Session   string          `json:"session"`
	SessionID string          `json:"session_id,omitempty"`
	CleanedUp bool            `json:"cleaned_up,omitempty"`
	Workers   []*store.Worker `json:"workers,omitempty"`
	Results   []ReadEnvelope  `json:"results,omitempty"`
}

// Swarm runs a full multi-worker fan-out (spawn -> wait -> cleanup) in one deterministic Go call.
// Concurrency <= 0 launches all targets simultaneously (default, fastest).
// Concurrency > 0 runs a bounded worker pool of at most Concurrency active tabs at once.
func (b *Bridge) Swarm(ctx context.Context, req SwarmRequest) (*SwarmResult, error) {
	if len(req.Targets) == 0 {
		return nil, fmt.Errorf("at least one swarm target is required")
	}
	sessionName := strings.TrimSpace(req.SessionName)
	if sessionName == "" {
		sessionName = "swarm-" + store.NewID("s")[2:]
	}

	buildSpawnReq := func(i int, t SwarmTarget, sessionID string) SpawnRequest {
		label := strings.TrimSpace(t.Label)
		if label == "" {
			label = fmt.Sprintf("w%d", i+1)
		}
		prompt := strings.TrimSpace(t.Prompt)
		if req.SharedBrief != "" {
			if prompt != "" {
				prompt = req.SharedBrief + "\n\n" + prompt
			} else {
				prompt = req.SharedBrief
			}
		}
		sr := SpawnRequest{
			Harness:      t.Harness,
			Model:        t.Model,
			Effort:       t.Effort,
			Mode:         req.Mode,
			Layout:       "window",
			Label:        label,
			Cwd:            req.Cwd,
			Prompt:         prompt,
			JSONSchemaFile: req.JSONSchemaFile,
			Worktree:       req.Worktree,
			WorktreeBase: req.WorktreeBase,
			Server:       req.Server,
			Yolo:         req.Yolo,
			AllowNested:  req.AllowNested,
		}
		if sessionID != "" {
			sr.SessionID = sessionID
		} else {
			sr.SessionName = sessionName
		}
		return sr
	}

	// Bounded worker pool path (only when --concurrency N < len(targets) and waiting).
	if req.Wait && req.Concurrency > 0 && req.Concurrency < len(req.Targets) {
		return b.swarmBounded(ctx, sessionName, req, buildSpawnReq)
	}

	// Unlimited parallel path (default): worker 0 creates/reuses the named session,
	// then workers 1..N-1 spawn concurrently into that same session for maximum speed.
	first, err := b.Spawn(ctx, buildSpawnReq(0, req.Targets[0], ""))
	if err != nil {
		return nil, fmt.Errorf("swarm worker 1: %w", err)
	}
	sessionID := first.SessionID

	spawned := make([]*store.Worker, len(req.Targets))
	spawned[0] = first
	if len(req.Targets) > 1 {
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			firstErr error
		)
		for i := 1; i < len(req.Targets); i++ {
			wg.Add(1)
			go func(idx int, t SwarmTarget) {
				defer wg.Done()
				w, serr := b.Spawn(ctx, buildSpawnReq(idx, t, sessionID))
				mu.Lock()
				defer mu.Unlock()
				if serr != nil && firstErr == nil {
					firstErr = fmt.Errorf("swarm worker %d: %w", idx+1, serr)
					return
				}
				spawned[idx] = w
			}(i, req.Targets[i])
		}
		wg.Wait()
		if firstErr != nil {
			if req.Cleanup {
				_, _, _ = b.KillSession(ctx, req.Server, sessionName, req.Worktree, true)
			}
			return nil, firstErr
		}
	}

	ids := make([]string, len(spawned))
	for i, w := range spawned {
		ids[i] = w.ID
	}

	out := &SwarmResult{
		Session:   sessionName,
		SessionID: sessionID,
	}
	if !req.Wait {
		out.Workers = spawned
		return out, nil
	}

	envs, waitErr := b.Wait(ctx, ids, false, req.Timeout)
	out.Results = envs
	if waitErr == nil && req.Cleanup && !req.Worktree {
		_, _, _ = b.KillSession(ctx, req.Server, sessionName, false, true)
		out.CleanedUp = true
	}
	return out, waitErr
}

func (b *Bridge) swarmBounded(
	ctx context.Context,
	sessionName string,
	req SwarmRequest,
	buildSpawnReq func(int, SwarmTarget, string) SpawnRequest,
) (*SwarmResult, error) {
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	// Ensure the named session exists via worker 0 before fanning out remaining slots.
	results := make([]ReadEnvelope, len(req.Targets))
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		firstErr  error
		sessionID string
	)

	sem := make(chan struct{}, req.Concurrency)
	runOne := func(idx int, w *store.Worker, spawnErr error) {
		defer func() {
			<-sem
			wg.Done()
		}()
		if spawnErr != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("swarm worker %d: %w", idx+1, spawnErr)
			}
			mu.Unlock()
			return
		}
		envs, werr := b.Wait(ctx, []string{w.ID}, false, 0)
		if len(envs) > 0 {
			results[idx] = envs[0]
		}
		if werr != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("swarm worker %d wait: %w", idx+1, werr)
			}
			mu.Unlock()
		}
		// Close finished slot tab immediately when not keeping worktrees (keeps peak tabs <= concurrency).
		if req.Cleanup && !req.Worktree {
			_, _ = b.Kill(ctx, w.ID, false)
			_ = b.Store.Delete(w.ID)
		}
	}

	// Launch worker 0 first to establish sessionID cleanly.
	sem <- struct{}{}
	w0, err0 := b.Spawn(ctx, buildSpawnReq(0, req.Targets[0], ""))
	if err0 != nil {
		<-sem
		return nil, fmt.Errorf("swarm worker 1: %w", err0)
	}
	sessionID = w0.SessionID
	wg.Add(1)
	go runOne(0, w0, nil)

	for i := 1; i < len(req.Targets); i++ {
		select {
		case <-ctx.Done():
			mu.Lock()
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			mu.Unlock()
			goto done
		case sem <- struct{}{}:
		}
		w, serr := b.Spawn(ctx, buildSpawnReq(i, req.Targets[i], ""))
		wg.Add(1)
		go runOne(i, w, serr)
	}

done:
	wg.Wait()
	out := &SwarmResult{
		Session:   sessionName,
		SessionID: sessionID,
		Results:   results,
	}
	if firstErr == nil && req.Cleanup && !req.Worktree {
		_, _, _ = b.KillSession(ctx, req.Server, sessionName, false, true)
		out.CleanedUp = true
	}
	return out, firstErr
}

// ParseModelTarget parses "model" or "model@harness" (e.g. "opus@agy") cleanly.
func ParseModelTarget(spec string) (model, harnessName string) {
	spec = strings.TrimSpace(spec)
	if idx := strings.LastIndex(spec, "@"); idx > 0 && idx < len(spec)-1 {
		return strings.TrimSpace(spec[:idx]), strings.TrimSpace(spec[idx+1:])
	}
	return spec, ""
}

// Spawn creates a Rex block running the requested harness/model/effort and records it.
func (b *Bridge) Spawn(ctx context.Context, req SpawnRequest) (*store.Worker, error) {
	// Recursion guard: prevent spawned workers (TREX_DEPTH >= maxDepth) from spawning
	// runaway sub-workers unless their parent granted nesting via --allow-nested / --max-depth.
	currentDepth := envInt("TREX_DEPTH", 0)
	maxDepth := envInt("TREX_MAX_DEPTH", 1)
	if currentDepth == 0 && req.MaxDepth > 0 {
		maxDepth = req.MaxDepth
	}
	if currentDepth >= maxDepth {
		return nil, fmt.Errorf(
			"recursion guard: refused spawn at TREX_DEPTH=%d (max=%d). Subagents must do the work themselves unless their parent spawned them with --allow-nested",
			currentDepth, maxDepth,
		)
	}
	childDepth := currentDepth + 1
	childMaxDepth := maxDepth
	if req.AllowNested && childMaxDepth <= childDepth {
		childMaxDepth = childDepth + 1
	}

	if req.Alias != "" {
		if a, ok := b.Config.ResolveAlias(req.Alias); ok {
			if req.Harness == "" {
				req.Harness = a.Harness
			}
			if req.Model == "" {
				req.Model = a.Model
			}
			if req.Effort == "" {
				req.Effort = a.Effort
			}
		} else if req.Model == "" {
			// Treat an unknown --alias as a fuzzy model query so callers never stall.
			req.Model = req.Alias
		}
	}

	if req.Harness != "" {
		req.Harness = harness.Normalize(req.Harness)
	}

	// Dynamic live catalog + fuzzy model resolution (defaults to native harness + high effort).
	if req.Harness != "shell" {
		entries := catalog.Discover(ctx, b.Store.Root, false)
		res, err := catalog.Resolve(entries, req.Harness, req.Model, req.Effort, b.Config.DefaultEffort, b.Config.HarnessPriority)
		if err != nil {
			// Refresh live catalog once on miss before failing.
			entries = catalog.Discover(ctx, b.Store.Root, true)
			res, err = catalog.Resolve(entries, req.Harness, req.Model, req.Effort, b.Config.DefaultEffort, b.Config.HarnessPriority)
			if err != nil {
				return nil, err
			}
		}
		req.Harness = res.Harness
		req.Model = res.Model
		req.Effort = res.Effort
	}

	if req.Harness == "" {
		return nil, fmt.Errorf("--model or --harness is required")
	}
	req.Harness = harness.Normalize(req.Harness)
	if req.Mode == "" {
		req.Mode = "interactive"
	}
	// OpenCode always runs via `opencode run --format json` (supports --model + session resume cleanly).
	if req.Harness == "opencode" {
		req.Mode = "oneshot"
	}
	if req.Layout == "" {
		req.Layout = b.Config.DefaultLayout
		if req.Layout == "" {
			req.Layout = "window"
		}
	}

	prompt := strings.TrimSpace(req.Prompt)
	if req.BriefFile != "" {
		data, err := os.ReadFile(req.BriefFile)
		if err != nil {
			return nil, fmt.Errorf("read brief file: %w", err)
		}
		if prompt != "" {
			prompt = prompt + "\n\n" + strings.TrimSpace(string(data))
		} else {
			prompt = strings.TrimSpace(string(data))
		}
	}

	cwd := req.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	workerID := store.NewID(req.Harness)
	label := req.Label
	if label == "" {
		if req.Model != "" {
			label = fmt.Sprintf("%s:%s", req.Harness, req.Model)
		} else {
			label = workerID
		}
	}

	var repoRoot, wtPath, branch, baseSHA string
	if req.Worktree {
		wt, err := worktree.Create(cwd, workerID, req.WorktreeBase)
		if err != nil {
			return nil, err
		}
		repoRoot = wt.RepoRoot
		wtPath = wt.WorktreePath
		branch = wt.Branch
		baseSHA = wt.BaseSHA
		cwd = wt.WorktreePath
	}

	if prompt != "" {
		_ = os.WriteFile(b.Store.BriefPath(workerID), []byte(prompt), 0o644)
	}

	var outputFile string
	if req.Mode == "oneshot" {
		outputFile = b.Store.OutputPath(workerID)
	}

	// Support --json-schema as either a file path or inline JSON schema string.
	schemaPath, schemaText, err := b.resolveSchemaInput(workerID, req.JSONSchemaFile)
	if err != nil {
		return nil, err
	}
	if schemaText != "" {
		// For interactive mode or harnesses without native schema flags (opencode),
		// append a strict JSON contract instruction so output stays machine-parseable.
		if req.Mode != "oneshot" || req.Harness == "opencode" {
			contract := fmt.Sprintf("Respond ONLY with valid JSON (no markdown fences, no commentary) matching this JSON Schema:\n%s", schemaText)
			if prompt != "" {
				prompt = prompt + "\n\n" + contract
			} else {
				prompt = contract
			}
		}
	}

	plan, err := harness.BuildCommand(harness.Spec{
		Harness:        req.Harness,
		Model:          req.Model,
		Effort:         req.Effort,
		Mode:           req.Mode,
		Yolo:           req.Yolo,
		Cwd:            cwd,
		Prompt:         prompt,
		OutputFile:     outputFile,
		JSONSchemaFile: schemaPath,
	})
	if err != nil {
		return nil, err
	}

	client := rex.NewClient(req.Server)
	parentSessionID, parentBlockID, _ := client.ResolveSession(ctx, "")
	if parentBlockID == "" {
		parentBlockID = strings.TrimSpace(os.Getenv("REX_BLOCK"))
	}

	env := map[string]any{
		"TREX_WORKER_ID": workerID,
		"TREX_STATE_DIR": b.Store.Root,
		"TREX_HARNESS":   req.Harness,
		"TREX_DEPTH":     strconv.Itoa(childDepth),
		"TREX_MAX_DEPTH": strconv.Itoa(childMaxDepth),
	}
	if parentBlockID != "" {
		env["TREX_PARENT_BLOCK"] = parentBlockID
	}
	if req.PushWake {
		env["TREX_PUSH_WAKE"] = "1"
	}

	// Preserve existing PATH plus user bin directories so Rex server finds CLIs cleanly.
	if mergedPath := buildAugmentedPath(); mergedPath != "" {
		env["PATH"] = mergedPath
	}

	keepOpen := req.KeepOpen || req.Mode == "oneshot"
	var (
		sessionID    string
		sessionLabel string
		spawnRes     *rex.SpawnResult
	)

	if name := strings.TrimSpace(req.SessionName); name != "" {
		sessionLabel = name
		if existing, found, err := client.FindSessionByLabel(ctx, name); err == nil && found {
			sessionID = existing.SessionID
			if existing.Label != "" {
				sessionLabel = existing.Label
			}
			anchor := ""
			if sessionID == parentSessionID {
				anchor = parentBlockID
			}
			spawnRes, err = client.SpawnBlock(ctx, rex.SpawnOptions{
				SessionID:  sessionID,
				AnchorID:   anchor,
				Layout:     req.Layout,
				SplitSide:  req.SplitSide,
				Label:      label,
				Cwd:        cwd,
				Command:    plan.Command,
				Env:        env,
				Focus:      req.Focus,
				KeepOpen:   keepOpen,
				DirectExec: true,
			})
			if err != nil {
				return nil, err
			}
		} else {
			// Create a brand-new named Rex session with this worker directly as Tab 1.
			spawnRes, err = client.CreateSessionWithBlock(ctx, name, rex.SpawnOptions{
				Label:      label,
				Cwd:        cwd,
				Command:    plan.Command,
				Env:        env,
				Focus:      req.Focus,
				KeepOpen:   keepOpen,
				DirectExec: true,
			})
			if err != nil {
				return nil, err
			}
			sessionID = spawnRes.SessionID
		}
	} else {
		sessionID, _, err = client.ResolveSession(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		if info, found, err := client.FindSessionByLabel(ctx, sessionID); err == nil && found {
			sessionLabel = info.Label
		}
		anchor := ""
		if sessionID == parentSessionID {
			anchor = parentBlockID
		}
		spawnRes, err = client.SpawnBlock(ctx, rex.SpawnOptions{
			SessionID:  sessionID,
			AnchorID:   anchor,
			Layout:     req.Layout,
			SplitSide:  req.SplitSide,
			Label:      label,
			Cwd:        cwd,
			Command:    plan.Command,
			Env:        env,
			Focus:      req.Focus,
			KeepOpen:   keepOpen,
			DirectExec: true,
		})
		if err != nil {
			return nil, err
		}
	}

	now := time.Now().UTC()
	w := &store.Worker{
		ID:              workerID,
		Label:           label,
		Harness:         req.Harness,
		Model:           req.Model,
		Effort:          req.Effort,
		Mode:            req.Mode,
		Layout:          req.Layout,
		Yolo:            req.Yolo,
		Server:          req.Server,
		SessionID:       spawnRes.SessionID,
		SessionLabel:    sessionLabel,
		WindowID:        spawnRes.WindowID,
		BlockID:         spawnRes.BlockID,
		ParentBlockID:   parentBlockID,
		ParentSessionID: parentSessionID,
		Cwd:             cwd,
		RepoRoot:        repoRoot,
		WorktreePath:    wtPath,
		Branch:          branch,
		WorktreeBaseSHA: baseSHA,
		JSONSchemaFile:  schemaPath,
		Depth:           childDepth,
		Status:          store.StatusRunning,
		StatusMessage:   "spawned",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if outputFile != "" {
		w.Result = &store.WorkerResult{OutputFile: outputFile, UpdatedAt: now}
	}
	if err := b.Store.Save(w); err != nil {
		return nil, err
	}
	return w, nil
}

// Send delivers a follow-up prompt to a running interactive worker (via Rex) or resumes a oneshot worker.
func (b *Bridge) Send(ctx context.Context, idOrLabel, text string) (*store.Worker, error) {
	w, err := b.Store.Get(idOrLabel)
	if err != nil {
		return nil, err
	}
	client := rex.NewClient(w.Server)

	if w.Mode == "oneshot" {
		outputFile := b.Store.OutputPath(w.ID)
		_ = os.Remove(outputFile)
		plan, err := harness.BuildCommand(harness.Spec{
			Harness:         w.Harness,
			Model:           w.Model,
			Effort:          w.Effort,
			Mode:            "oneshot",
			Yolo:            w.Yolo,
			Cwd:             w.Cwd,
			Prompt:          text,
			OutputFile:      outputFile,
			NativeSessionID: w.NativeSessionID,
		})
		if err != nil {
			return nil, err
		}
		res, err := client.SpawnBlock(ctx, rex.SpawnOptions{
			SessionID:  w.SessionID,
			Layout:     "window",
			Label:      w.Label,
			Cwd:        w.Cwd,
			Command:    plan.Command,
			Env:        map[string]any{"TREX_WORKER_ID": w.ID, "TREX_STATE_DIR": b.Store.Root, "PATH": buildAugmentedPath()},
			KeepOpen:   true,
			DirectExec: true,
		})
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		return b.Store.Update(w.ID, func(cur *store.Worker) {
			cur.BlockID = res.BlockID
			cur.WindowID = res.WindowID
			cur.Status = store.StatusRunning
			cur.StatusMessage = "follow-up turn"
			cur.LastSentAt = &now
			cur.Result = &store.WorkerResult{
				Turn:       cur.TurnCount,
				OutputFile: outputFile,
				UpdatedAt:  now,
			}
		})
	}

	if err := client.SendText(ctx, w.SessionID, w.BlockID, text, true); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	return b.Store.Update(w.ID, func(cur *store.Worker) {
		cur.Status = store.StatusRunning
		cur.StatusMessage = "prompt sent"
		cur.LastSentAt = &now
	})
}

// Wait blocks until all (or any, when waitAny=true) target workers settle,
// combining Rex server event streaming with hook/process state sync.
func (b *Bridge) Wait(ctx context.Context, ids []string, waitAny bool, timeout time.Duration) ([]ReadEnvelope, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("at least one worker id is required")
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	workers := make([]*store.Worker, 0, len(ids))
	sessions := map[string]string{} // sessionID -> server
	for _, id := range ids {
		w, err := b.Store.Get(id)
		if err != nil {
			return nil, err
		}
		workers = append(workers, w)
		sessions[w.SessionID] = w.Server
	}

	// Wake channel driven by Rex server events + periodic safety tick.
	wake := make(chan struct{}, 16)
	trigger := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	evCtx, evCancel := context.WithCancel(ctx)
	defer evCancel()
	for sid, srv := range sessions {
		go func(sessionID, server string) {
			client := rex.NewClient(server)
			_ = client.StreamEvents(evCtx, sessionID, func(_ rex.EventLine) {
				trigger()
			})
		}(sid, srv)
	}

	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()

	for {
		settledCount := 0
		envelopes := make([]ReadEnvelope, len(workers))
		for i, w := range workers {
			fresh, err := b.refreshWorker(ctx, w.ID)
			if err != nil {
				fresh = w
			}
			workers[i] = fresh
			envelopes[i] = b.toEnvelope(ctx, fresh, false)
			if fresh.Status.IsSettled() {
				settledCount++
			}
		}

		if (waitAny && settledCount > 0) || (!waitAny && settledCount == len(workers)) {
			return envelopes, nil
		}

		select {
		case <-ctx.Done():
			return envelopes, ctx.Err()
		case <-wake:
		case <-ticker.C:
		}
	}
}

// Read returns the compact result envelope for a worker (or raw terminal tail if rawCapture=true).
func (b *Bridge) Read(ctx context.Context, idOrLabel string, rawCapture bool) (*ReadEnvelope, error) {
	w, err := b.refreshWorker(ctx, idOrLabel)
	if err != nil {
		return nil, err
	}
	env := b.toEnvelope(ctx, w, rawCapture)
	return &env, nil
}

// ActiveWorkerIDs returns IDs of currently running/starting workers,
// optionally filtered by a Rex session label or ID.
func (b *Bridge) ActiveWorkerIDs(sessionFilter string) ([]string, error) {
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(sessionFilter))
	var ids []string
	for _, w := range all {
		if w.Status != store.StatusRunning && w.Status != store.StatusStarting {
			continue
		}
		if q != "" && !matchesSession(w, q) {
			continue
		}
		ids = append(ids, w.ID)
	}
	return ids, nil
}

// WorkersInSession returns all tracked workers belonging to a session label or ID.
func (b *Bridge) WorkersInSession(sessionFilter string) ([]*store.Worker, error) {
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(sessionFilter))
	var out []*store.Worker
	for _, w := range all {
		if q == "" || matchesSession(w, q) {
			out = append(out, w)
		}
	}
	return out, nil
}

func matchesSession(w *store.Worker, lowerFilter string) bool {
	return strings.ToLower(strings.TrimSpace(w.SessionLabel)) == lowerFilter ||
		strings.ToLower(strings.TrimSpace(w.SessionID)) == lowerFilter ||
		strings.HasSuffix(strings.ToLower(w.SessionID), lowerFilter)
}

// KillSession destroys an entire named Rex session and cleans up its tracked workers.
func (b *Bridge) KillSession(ctx context.Context, server, sessionNameOrID string, removeWorktree, purge bool) (string, int, error) {
	workers, err := b.WorkersInSession(sessionNameOrID)
	if err != nil {
		return "", 0, err
	}
	client := rex.NewClient(server)
	sessionID := ""
	if existing, found, err := client.FindSessionByLabel(ctx, sessionNameOrID); err == nil && found {
		sessionID = existing.SessionID
	}
	if sessionID == "" && len(workers) > 0 {
		sessionID = workers[0].SessionID
	}
	if sessionID != "" {
		_ = client.DestroySession(ctx, sessionID)
	}
	for _, w := range workers {
		if removeWorktree && w.WorktreePath != "" {
			_ = worktree.Remove(w.RepoRoot, w.WorktreePath, w.Branch)
		}
		if purge {
			_ = b.Store.Delete(w.ID)
		} else {
			_, _ = b.Store.Update(w.ID, func(cur *store.Worker) {
				cur.Status = store.StatusStopped
				cur.StatusMessage = "session killed"
			})
		}
	}
	if sessionID == "" && len(workers) == 0 {
		return "", 0, fmt.Errorf("session not found: %s", sessionNameOrID)
	}
	return sessionID, len(workers), nil
}

// Diff returns the full patch (committed + uncommitted + untracked) from a worker's worktree/checkout.
func (b *Bridge) Diff(idOrLabel string, statOnly bool) (*worktree.DiffResult, error) {
	w, err := b.Store.Get(idOrLabel)
	if err != nil {
		return nil, err
	}
	targetDir := w.WorktreePath
	if targetDir == "" {
		targetDir = w.Cwd
	}
	return worktree.FullDiff(targetDir, w.WorktreeBaseSHA, w.Branch, statOnly)
}

// Merge merges/squashes/cherry-picks a worker's worktree branch back into its main checkout,
// and optionally closes the Rex block, removes the worktree + branch, and purges worker state.
func (b *Bridge) Merge(ctx context.Context, idOrLabel, strategy string, noAutoCommit, keepWorktree, purge bool) (*worktree.MergeResult, error) {
	w, err := b.Store.Get(idOrLabel)
	if err != nil {
		return nil, err
	}
	res, err := worktree.Merge(w.RepoRoot, w.WorktreePath, w.Branch, w.WorktreeBaseSHA, w.ID, strategy, noAutoCommit)
	if err != nil {
		return nil, err
	}
	if !keepWorktree {
		client := rex.NewClient(w.Server)
		if w.BlockID != "" {
			_ = client.CloseBlock(ctx, w.SessionID, w.BlockID)
		}
		_ = worktree.Remove(w.RepoRoot, w.WorktreePath, w.Branch)
		if purge {
			_ = b.Store.Delete(w.ID)
		} else {
			_, _ = b.Store.Update(w.ID, func(cur *store.Worker) {
				cur.Status = store.StatusDone
				cur.StatusMessage = "merged"
			})
		}
	}
	return res, nil
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

// Kill closes a worker's Rex block and optionally removes its git worktree.
func (b *Bridge) Kill(ctx context.Context, idOrLabel string, removeWorktree bool) (*store.Worker, error) {
	w, err := b.Store.Get(idOrLabel)
	if err != nil {
		return nil, err
	}
	client := rex.NewClient(w.Server)
	if w.BlockID != "" {
		_ = client.CloseBlock(ctx, w.SessionID, w.BlockID)
	}
	if removeWorktree && w.WorktreePath != "" {
		_ = worktree.Remove(w.RepoRoot, w.WorktreePath, w.Branch)
	}
	return b.Store.Update(w.ID, func(cur *store.Worker) {
		cur.Status = store.StatusStopped
		cur.StatusMessage = "killed"
	})
}

// Attach focuses a live interactive worker pane, or launches a native interactive resume pane.
func (b *Bridge) Attach(ctx context.Context, idOrLabel string) (*store.Worker, error) {
	w, err := b.refreshWorker(ctx, idOrLabel)
	if err != nil {
		return nil, err
	}
	client := rex.NewClient(w.Server)
	// If the worker block is still alive and interactive, just focus it.
	if w.Mode == "interactive" && w.BlockID != "" {
		if proc, err := client.ProcessState(ctx, w.SessionID, w.BlockID); err == nil && !proc.Exited {
			if err := client.FocusBlock(ctx, w.SessionID, w.BlockID); err == nil {
				return w, nil
			}
		}
	}
	// Otherwise open a new interactive Rex window resuming the native session.
	cmd, err := harness.BuildResumeCommand(w.Harness, w.NativeSessionID, w.Yolo)
	if err != nil {
		return nil, err
	}
	res, err := client.SpawnBlock(ctx, rex.SpawnOptions{
		SessionID:  w.SessionID,
		Layout:     "window",
		Label:      w.Label + " (attached)",
		Cwd:        w.Cwd,
		Command:    cmd,
		Env:        map[string]any{"TREX_WORKER_ID": w.ID, "TREX_STATE_DIR": b.Store.Root, "PATH": buildAugmentedPath()},
		Focus:      true,
		DirectExec: true,
	})
	if err != nil {
		return nil, err
	}
	return b.Store.Update(w.ID, func(cur *store.Worker) {
		cur.BlockID = res.BlockID
		cur.WindowID = res.WindowID
		cur.Mode = "interactive"
		cur.Status = store.StatusRunning
		cur.StatusMessage = "attached"
	})
}

// refreshWorker reconciles stored worker state with live Rex process & OSC 7501 status.
func (b *Bridge) refreshWorker(ctx context.Context, idOrLabel string) (*store.Worker, error) {
	w, err := b.Store.Get(idOrLabel)
	if err != nil {
		return nil, err
	}
	if w.BlockID == "" {
		return w, nil
	}

	client := rex.NewClient(w.Server)

	// 1. Check live process exit (authoritative for oneshot workers and crashed TUIs).
	proc, procErr := client.ProcessState(ctx, w.SessionID, w.BlockID)
	if procErr != nil {
		// If block was closed while running, mark done/stopped.
		if w.Status == store.StatusRunning || w.Status == store.StatusStarting {
			return b.finalizeFromOutput(ctx, w, nil, store.StatusDone, "block closed")
		}
		return w, nil
	}
	if proc != nil && (proc.Exited || proc.LastExit != nil) {
		var code *int
		status := store.StatusDone
		msg := "exited"
		if proc.LastExit != nil && proc.LastExit.Code != nil {
			code = proc.LastExit.Code
			if *code != 0 {
				status = store.StatusError
				msg = fmt.Sprintf("exit code %d", *code)
			}
		}
		if w.Status != status || w.Result == nil || w.Result.Summary == "" {
			return b.finalizeFromOutput(ctx, w, code, status, msg)
		}
		return w, nil
	}

	// 2. Check OSC 7501 status records emitted natively by harnesses (codex, claude-code, antigravity) or hooks.
	if recs, err := client.ProgramStatus(ctx, w.SessionID, w.BlockID); err == nil && len(recs) > 0 {
		rec := recs[0]
		turnStart := w.CreatedAt
		if w.LastSentAt != nil && w.LastSentAt.After(turnStart) {
			turnStart = *w.LastSentAt
		}
		recTime, hasTime := parseRFC3339(rec.UpdatedAt)
		switch rec.State {
		case "blocked":
			if w.Status != store.StatusBlocked {
				return b.Store.Update(w.ID, func(cur *store.Worker) {
					cur.Status = store.StatusBlocked
					cur.StatusMessage = rec.Msg
				})
			}
		case "error":
			if w.Status != store.StatusError {
				return b.Store.Update(w.ID, func(cur *store.Worker) {
					cur.Status = store.StatusError
					cur.StatusMessage = rec.Msg
				})
			}
		case "done":
			// Fallback settlement if the harness emitted native OSC 7501 `done` after this turn began
			// (e.g. hookless CLIs or before a hook writes). Wait briefly so a Stop hook wins if present.
			if (w.Status == store.StatusRunning || w.Status == store.StatusStarting) &&
				hasTime && recTime.After(turnStart) && time.Since(recTime) > 1500*time.Millisecond {
				return b.Store.Update(w.ID, func(cur *store.Worker) {
					cur.TurnCount++
					cur.Status = store.StatusIdle
					cur.StatusMessage = "done (osc 7501)"
					diffStat, files := worktree.DiffSummary(cur.Cwd)
					if cur.Result == nil {
						cur.Result = &store.WorkerResult{}
					}
					cur.Result.Turn = cur.TurnCount
					if cur.Result.Summary == "" && strings.TrimSpace(rec.Msg) != "" {
						cur.Result.Summary = strings.TrimSpace(rec.Msg)
					}
					cur.Result.DiffStat = diffStat
					cur.Result.FilesChanged = files
					cur.Result.UpdatedAt = time.Now().UTC()
				})
			}
		}
	}

	return w, nil
}

func parseRFC3339(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func (b *Bridge) finalizeFromOutput(ctx context.Context, w *store.Worker, exitCode *int, status store.WorkerStatus, msg string) (*store.Worker, error) {
	var summary, nativeSessionID, outFile string
	if w.Result != nil {
		summary = w.Result.Summary
		outFile = w.Result.OutputFile
	}
	if outFile == "" {
		candidate := b.Store.OutputPath(w.ID)
		if _, err := os.Stat(candidate); err == nil {
			outFile = candidate
		}
	}
	if summary == "" && outFile != "" {
		if raw, err := os.ReadFile(outFile); err == nil {
			summary, nativeSessionID = harness.ParseOneshotOutput(w.Harness, raw)
		}
	}
	// Fallback only for shell/hookless oneshot commands that wrote directly to terminal without an output file.
	if summary == "" && w.Mode == "oneshot" && w.BlockID != "" {
		client := rex.NewClient(w.Server)
		if capText, err := client.Capture(ctx, w.SessionID, w.BlockID); err == nil {
			summary = tailLines(strings.TrimSpace(capText), 80)
		}
	}

	diffStat, files := worktree.DiffSummary(w.Cwd)
	return b.Store.Update(w.ID, func(cur *store.Worker) {
		wasActive := cur.Status == store.StatusRunning || cur.Status == store.StatusStarting
		cur.Status = status
		cur.StatusMessage = msg
		if nativeSessionID != "" {
			cur.NativeSessionID = nativeSessionID
		}
		if wasActive || cur.TurnCount == 0 {
			cur.TurnCount++
		}
		if cur.Result == nil {
			cur.Result = &store.WorkerResult{}
		}
		cur.Result.Turn = cur.TurnCount
		if summary != "" {
			cur.Result.Summary = summary
		}
		cur.Result.DiffStat = diffStat
		cur.Result.FilesChanged = files
		cur.Result.ExitCode = exitCode
		cur.Result.OutputFile = outFile
		cur.Result.UpdatedAt = time.Now().UTC()
	})
}

func (b *Bridge) toEnvelope(ctx context.Context, w *store.Worker, rawCapture bool) ReadEnvelope {
	env := ReadEnvelope{
		ID:              w.ID,
		Label:           w.Label,
		Harness:         w.Harness,
		Model:           w.Model,
		Effort:          w.Effort,
		Mode:            w.Mode,
		Status:          w.Status,
		StatusMessage:   w.StatusMessage,
		Turn:            w.TurnCount,
		BlockID:         w.BlockID,
		SessionID:       w.SessionID,
		SessionLabel:    w.SessionLabel,
		NativeSessionID: w.NativeSessionID,
		WorktreePath:    w.WorktreePath,
		Branch:          w.Branch,
	}
	if w.Result != nil {
		env.Summary = w.Result.Summary
		if w.JSONSchemaFile != "" && strings.TrimSpace(w.Result.Summary) != "" {
			if parsed := extractValidJSON(w.Result.Summary); len(parsed) > 0 {
				env.OutputJSON = parsed
			}
		}
		env.DiffStat = w.Result.DiffStat
		env.FilesChanged = w.Result.FilesChanged
		env.ExitCode = w.Result.ExitCode
		env.TranscriptPath = w.Result.TranscriptPath
		env.OutputFile = w.Result.OutputFile
	}
	if rawCapture && w.BlockID != "" {
		client := rex.NewClient(w.Server)
		if capText, err := client.Capture(ctx, w.SessionID, w.BlockID); err == nil {
			env.Summary = tailLines(strings.TrimSpace(capText), 120)
		}
	}
	return env
}

func (b *Bridge) resolveSchemaInput(workerID, raw string) (path string, text string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	if strings.HasPrefix(raw, "{") {
		if !json.Valid([]byte(raw)) {
			return "", "", fmt.Errorf("invalid inline --json-schema JSON")
		}
		path = filepath.Join(b.Store.Root, "briefs", workerID+".schema.json")
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			return "", "", err
		}
		return path, raw, nil
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", "", fmt.Errorf("read --json-schema %q: %w", raw, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if !json.Valid([]byte(trimmed)) {
		return "", "", fmt.Errorf("invalid JSON in schema file %q", raw)
	}
	return abs, trimmed, nil
}

func extractValidJSON(s string) json.RawMessage {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "```") {
		if nl := strings.IndexByte(t, '\n'); nl >= 0 {
			t = t[nl+1:]
		}
		if end := strings.LastIndex(t, "```"); end >= 0 {
			t = t[:end]
		}
		t = strings.TrimSpace(t)
	}
	if json.Valid([]byte(t)) {
		return json.RawMessage(t)
	}
	return nil
}

func tailLines(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}

func buildAugmentedPath() string {
	home, _ := os.UserHomeDir()
	extras := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".npm-global", "bin"),
		filepath.Join(home, ".bun", "bin"),
		filepath.Join(home, ".cargo", "bin"),
		"/opt/homebrew/bin",
		"/home/linuxbrew/.linuxbrew/bin",
		"/usr/local/bin",
	}
	cur := os.Getenv("PATH")
	seen := map[string]bool{}
	var parts []string
	for _, p := range extras {
		if p != "" && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	for _, p := range strings.Split(cur, ":") {
		if p != "" && !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
}

// MarshalJSONCompact marshals any value as clean indented JSON for CLI output.
func MarshalJSONCompact(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}
