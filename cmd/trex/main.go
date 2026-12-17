package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/aaaxn/trex/internal/bridge"
	"github.com/aaaxn/trex/internal/catalog"
	"github.com/aaaxn/trex/internal/config"
	"github.com/aaaxn/trex/internal/hook"
	"github.com/aaaxn/trex/internal/setup"
	"github.com/aaaxn/trex/internal/store"
)

const version = "0.1.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "trex: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage()
		return nil
	}

	cfg := config.Load()
	st, err := store.New(config.StateDir())
	if err != nil {
		return err
	}
	b := bridge.New(cfg, st)

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "spawn":
		return cmdSpawn(b, cfg, rest)
	case "swarm":
		return cmdSwarm(b, cfg, rest)
	case "send":
		return cmdSend(b, rest)
	case "wait":
		return cmdWait(b, rest)
	case "read":
		return cmdRead(b, rest)
	case "diff":
		return cmdDiff(b, rest)
	case "merge":
		return cmdMerge(b, rest)
	case "ls", "list":
		return cmdList(b, rest)
	case "attach":
		return cmdAttach(b, rest)
	case "kill", "stop":
		return cmdKill(b, rest)
	case "hook":
		return cmdHook(st, rest)
	case "setup":
		return cmdSetup(rest)
	case "models":
		return cmdModels(st, cfg, rest)
	case "aliases":
		return cmdAliases(cfg)
	case "version", "--version":
		fmt.Printf("trex %s\n", version)
		return nil
	default:
		return fmt.Errorf("unknown command %q (run `trex --help`)", sub)
	}
}

func cmdSpawn(b *bridge.Bridge, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("spawn", flag.ContinueOnError)
	alias := fs.String("alias", "", "optional user-defined alias from config.json")
	harnessName := fs.String("harness", "", "target harness override: codex | claude | agy | opencode | shell (defaults to model's native harness)")
	model := fs.String("model", "", "model name or fuzzy query (e.g. \"deepseek flash\", \"fable\", \"opus\")")
	effort := fs.String("effort", "", "reasoning effort override (defaults to high)")
	oneshot := fs.Bool("oneshot", false, "run headless oneshot mode instead of interactive TUI")
	layout := fs.String("layout", cfg.DefaultLayout, "Rex layout: window | split | detached")
	side := fs.String("side", "right", "split side when --layout=split: right | left | above | below")
	label := fs.String("label", "", "display label for the Rex tab/pane")
	cwd := fs.String("cwd", "", "working directory (defaults to current dir)")
	prompt := fs.String("prompt", "", "initial prompt/instructions (or pass positional arg / stdin)")
	briefFile := fs.String("brief-file", "", "read initial prompt from file (saves parent output tokens on fan-out)")
	jsonSchema := fs.String("json-schema", "", "optional JSON schema file for oneshot structured output")
	wt := fs.Bool("worktree", false, "create an isolated git worktree for this worker")
	wtBase := fs.String("worktree-base", "HEAD", "base ref for --worktree")
	server := fs.String("S", "", "remote Rex server host label or ssh://... address")
	sessionID := fs.String("s", "", "target Rex session ID")
	sessionName := fs.String("session-name", "", "find or create a named Rex session (e.g. \"research: llms\")")
	sessionAlias := fs.String("session", "", "alias for --session-name")
	focus := fs.Bool("focus", false, "focus the new Rex pane")
	keepOpen := fs.Bool("keep-open", false, "keep Rex pane open after exit")
	yolo := fs.Bool("yolo", cfg.DefaultYolo, "bypass permissions / approvals (full access)")
	pushWake := fs.Bool("push-wake", false, "inject a wake line into parent Rex pane on Stop hook when parent is idle")
	allowNested := fs.Bool("allow-nested", false, "permit the spawned child to spawn nested sub-workers (bumps child max depth)")
	maxDepth := fs.Int("max-depth", 0, "max nesting depth from top-level (default 1)")
	waitFlag := fs.Bool("wait", false, "block until the worker completes and return its result envelope")
	timeout := fs.Duration("timeout", 0, "optional wait timeout when --wait is set")
	if err := fs.Parse(args); err != nil {
		return err
	}

	p := *prompt
	if p == "" && fs.NArg() > 0 {
		p = strings.Join(fs.Args(), " ")
	}
	if p == "" && *briefFile == "" && isStdinPiped() {
		data, _ := io.ReadAll(os.Stdin)
		p = strings.TrimSpace(string(data))
	}

	mode := "interactive"
	if *oneshot {
		mode = "oneshot"
	}

	chosenSessionName := *sessionName
	if chosenSessionName == "" {
		chosenSessionName = *sessionAlias
	}

	ctx := context.Background()
	w, err := b.Spawn(ctx, bridge.SpawnRequest{
		Alias:          *alias,
		Harness:        *harnessName,
		Model:          *model,
		Effort:         *effort,
		Mode:           mode,
		Layout:         *layout,
		SplitSide:      *side,
		Label:          *label,
		Cwd:            *cwd,
		Prompt:         p,
		BriefFile:      *briefFile,
		JSONSchemaFile: *jsonSchema,
		Worktree:       *wt,
		WorktreeBase:   *wtBase,
		Server:         *server,
		SessionID:      *sessionID,
		SessionName:    chosenSessionName,
		Focus:          *focus,
		KeepOpen:       *keepOpen,
		Yolo:           *yolo,
		PushWake:       *pushWake,
		AllowNested:    *allowNested,
		MaxDepth:       *maxDepth,
	})
	if err != nil {
		return err
	}

	if *waitFlag {
		envs, waitErr := b.Wait(ctx, []string{w.ID}, false, *timeout)
		fmt.Println(bridge.MarshalJSONCompact(envs[0]))
		return waitErr
	}

	fmt.Println(bridge.MarshalJSONCompact(map[string]any{
		"id":            w.ID,
		"label":         w.Label,
		"harness":       w.Harness,
		"model":         w.Model,
		"effort":        w.Effort,
		"mode":          w.Mode,
		"layout":        w.Layout,
		"session_id":    w.SessionID,
		"session_label": w.SessionLabel,
		"window_id":     w.WindowID,
		"block_id":      w.BlockID,
		"cwd":           w.Cwd,
		"worktree_path": w.WorktreePath,
		"branch":        w.Branch,
		"depth":         w.Depth,
		"status":        w.Status,
	}))
	return nil
}

func cmdSwarm(b *bridge.Bridge, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("swarm", flag.ContinueOnError)
	sessionName := fs.String("session", "", "named Rex session for this swarm (auto-generated if omitted)")
	model := fs.String("model", "", "model query for all workers (use with --count N)")
	modelsCSV := fs.String("models", "", "comma-separated models (supports model@harness, e.g. \"deepseek flash,opus@agy\")")
	harnessName := fs.String("harness", "", "optional harness override for all workers")
	effort := fs.String("effort", "", "reasoning effort override (defaults to high)")
	count := fs.Int("count", 0, "number of workers to spawn when using --model")
	concurrency := fs.Int("concurrency", 0, "max live workers at once (0 = unlimited, all run simultaneously)")
	oneshot := fs.Bool("oneshot", false, "run headless oneshot mode")
	cwd := fs.String("cwd", "", "working directory")
	prompt := fs.String("prompt", "", "shared prompt for all workers (or pass separate positional prompts)")
	briefFile := fs.String("brief-file", "", "shared brief file for all workers")
	jsonSchema := fs.String("json-schema", "", "JSON schema file path or inline JSON string to enforce structured output")
	wt := fs.Bool("worktree", false, "give each worker an isolated git worktree")
	wtBase := fs.String("worktree-base", "HEAD", "base ref for --worktree")
	server := fs.String("S", "", "remote Rex server host label")
	yolo := fs.Bool("yolo", cfg.DefaultYolo, "bypass permissions / approvals")
	allowNested := fs.Bool("allow-nested", false, "allow swarm workers to spawn nested sub-workers")
	noWait := fs.Bool("no-wait", false, "return immediately after spawning without waiting")
	keepOpen := fs.Bool("keep-open", false, "keep the named Rex session open after results arrive")
	timeout := fs.Duration("timeout", 0, "optional wait timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}

	shared := strings.TrimSpace(*prompt)
	if *briefFile != "" {
		data, err := os.ReadFile(*briefFile)
		if err != nil {
			return fmt.Errorf("read brief file: %w", err)
		}
		if shared != "" {
			shared = shared + "\n\n" + strings.TrimSpace(string(data))
		} else {
			shared = strings.TrimSpace(string(data))
		}
	}
	perWorkerPrompts := fs.Args()
	if shared == "" && len(perWorkerPrompts) == 0 && isStdinPiped() {
		data, _ := io.ReadAll(os.Stdin)
		shared = strings.TrimSpace(string(data))
	}

	var modelSpecs []string
	if strings.TrimSpace(*modelsCSV) != "" {
		for _, part := range strings.Split(*modelsCSV, ",") {
			if p := strings.TrimSpace(part); p != "" {
				modelSpecs = append(modelSpecs, p)
			}
		}
	} else if strings.TrimSpace(*model) != "" {
		n := *count
		if n <= 0 {
			if len(perWorkerPrompts) > 0 {
				n = len(perWorkerPrompts)
			} else {
				n = 2
			}
		}
		for i := 0; i < n; i++ {
			modelSpecs = append(modelSpecs, strings.TrimSpace(*model))
		}
	}
	if len(modelSpecs) == 0 {
		return fmt.Errorf("usage: trex swarm --session \"name\" --model \"deepseek flash\" --count 2 --prompt \"...\" (or --models \"m1,m2\")")
	}

	targets := make([]bridge.SwarmTarget, len(modelSpecs))
	for i, spec := range modelSpecs {
		m, h := bridge.ParseModelTarget(spec)
		if h == "" {
			h = *harnessName
		}
		p := ""
		if i < len(perWorkerPrompts) {
			p = perWorkerPrompts[i]
		} else if len(perWorkerPrompts) == 1 {
			p = perWorkerPrompts[0]
		}
		targets[i] = bridge.SwarmTarget{
			Label:   fmt.Sprintf("w%d", i+1),
			Harness: h,
			Model:   m,
			Effort:  *effort,
			Prompt:  p,
		}
	}

	mode := "interactive"
	if *oneshot {
		mode = "oneshot"
	}
	res, err := b.Swarm(context.Background(), bridge.SwarmRequest{
		SessionName:    *sessionName,
		Targets:        targets,
		SharedBrief:    shared,
		JSONSchemaFile: *jsonSchema,
		Mode:           mode,
		Cwd:          *cwd,
		Worktree:     *wt,
		WorktreeBase: *wtBase,
		Server:       *server,
		Yolo:         *yolo,
		AllowNested:  *allowNested,
		Wait:         !*noWait,
		Cleanup:      !*keepOpen,
		Concurrency:  *concurrency,
		Timeout:      *timeout,
	})
	if res != nil {
		fmt.Println(bridge.MarshalJSONCompact(res))
	}
	return err
}

func cmdSend(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	briefFile := fs.String("brief-file", "", "read message from file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: trex send <worker-id> <message>")
	}
	id := fs.Arg(0)
	var text string
	if *briefFile != "" {
		data, err := os.ReadFile(*briefFile)
		if err != nil {
			return err
		}
		text = strings.TrimSpace(string(data))
	} else if fs.NArg() > 1 {
		text = strings.Join(fs.Args()[1:], " ")
	} else if isStdinPiped() {
		data, _ := io.ReadAll(os.Stdin)
		text = strings.TrimSpace(string(data))
	}
	if text == "" {
		return fmt.Errorf("message text is required")
	}
	w, err := b.Send(context.Background(), id, text)
	if err != nil {
		return err
	}
	fmt.Println(bridge.MarshalJSONCompact(map[string]any{
		"id":       w.ID,
		"status":   w.Status,
		"block_id": w.BlockID,
	}))
	return nil
}

func cmdWait(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	waitAll := fs.Bool("all", false, "wait for all currently running workers")
	sessionFilter := fs.String("session", "", "wait for all running workers in a named Rex session")
	waitAny := fs.Bool("any", false, "return as soon as any listed worker settles")
	cleanup := fs.Bool("cleanup", false, "close finished worker tabs (or destroy the --session) and purge state after reading results")
	rmWT := fs.Bool("rm-worktree", false, "also remove worker git worktrees when --cleanup is set")
	timeout := fs.Duration("timeout", 0, "optional wait timeout (e.g. 10m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	ids := fs.Args()
	if len(ids) == 0 && (*waitAll || *sessionFilter != "") {
		var err error
		ids, err = b.ActiveWorkerIDs(*sessionFilter)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			// Return already-settled workers in that session if any, else empty list.
			if *sessionFilter != "" {
				ws, _ := b.WorkersInSession(*sessionFilter)
				var envs []bridge.ReadEnvelope
				for _, w := range ws {
					if env, err := b.Read(ctx, w.ID, false); err == nil {
						envs = append(envs, *env)
					}
				}
				if *cleanup {
					_, _, _ = b.KillSession(ctx, "", *sessionFilter, *rmWT, true)
				}
				fmt.Println(bridge.MarshalJSONCompact(envs))
				return nil
			}
			fmt.Println("[]")
			return nil
		}
	}
	if len(ids) == 0 {
		return fmt.Errorf("usage: trex wait [--all | --session <name> | <worker-id>...] [--cleanup]")
	}
	envs, err := b.Wait(ctx, ids, *waitAny, *timeout)
	if *cleanup && err == nil {
		if *sessionFilter != "" {
			_, _, _ = b.KillSession(ctx, "", *sessionFilter, *rmWT, true)
		} else {
			for _, env := range envs {
				if _, kerr := b.Kill(ctx, env.ID, *rmWT); kerr == nil {
					_ = b.Store.Delete(env.ID)
				}
			}
		}
	}
	if len(envs) == 1 && !*waitAll && *sessionFilter == "" {
		fmt.Println(bridge.MarshalJSONCompact(envs[0]))
	} else {
		fmt.Println(bridge.MarshalJSONCompact(envs))
	}
	return err
}

func cmdDiff(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	statOnly := fs.Bool("stat", false, "show only diff stat and untracked file list")
	asJSON := fs.Bool("json", false, "output structured JSON instead of plain patch text")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: trex diff [--stat] [--json] <worker-id>")
	}
	res, err := b.Diff(fs.Arg(0), *statOnly)
	if err != nil {
		return err
	}
	if *asJSON {
		fmt.Println(bridge.MarshalJSONCompact(res))
		return nil
	}
	if *statOnly {
		if res.Stat != "" {
			fmt.Println(res.Stat)
		}
		if len(res.UntrackedFiles) > 0 {
			fmt.Printf("Untracked: %s\n", strings.Join(res.UntrackedFiles, ", "))
		}
		if res.Stat == "" && len(res.UntrackedFiles) == 0 {
			fmt.Println("(no changes)")
		}
		return nil
	}
	if res.Patch == "" {
		fmt.Println("(no changes)")
		return nil
	}
	fmt.Println(res.Patch)
	return nil
}

func cmdMerge(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	strategy := fs.String("strategy", "merge", "integration strategy: merge | squash | cherry-pick")
	noAutoCommit := fs.Bool("no-auto-commit", false, "fail instead of auto-committing uncommitted worktree edits")
	keepWorktree := fs.Bool("keep-worktree", false, "keep the worker Rex block, git worktree, and branch after merging")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: trex merge [--strategy merge|squash|cherry-pick] [--keep-worktree] <worker-id>")
	}
	res, err := b.Merge(context.Background(), fs.Arg(0), *strategy, *noAutoCommit, *keepWorktree, !*keepWorktree)
	if err != nil {
		return err
	}
	fmt.Println(bridge.MarshalJSONCompact(res))
	return nil
}

func cmdRead(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	raw := fs.Bool("raw", false, "capture raw terminal scrollback tail instead of clean hook/output summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: trex read [--raw] <worker-id>")
	}
	env, err := b.Read(context.Background(), fs.Arg(0), *raw)
	if err != nil {
		return err
	}
	fmt.Println(bridge.MarshalJSONCompact(env))
	return nil
}

func cmdList(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	sessionFilter := fs.String("session", "", "filter by session name or ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	workers, err := b.WorkersInSession(*sessionFilter)
	if err != nil {
		return err
	}
	if *asJSON {
		fmt.Println(bridge.MarshalJSONCompact(workers))
		return nil
	}
	if len(workers) == 0 {
		fmt.Println("No workers.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSESSION\tHARNESS\tMODEL\tMODE\tSTATUS\tTURNS\tBLOCK\tLABEL")
	for _, w := range workers {
		model := w.Model
		if w.Effort != "" {
			model += " (" + w.Effort + ")"
		}
		sess := w.SessionLabel
		if sess == "" {
			sess = shortID(w.SessionID)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			w.ID, sess, w.Harness, model, w.Mode, w.Status, w.TurnCount, shortID(w.BlockID), w.Label)
	}
	return tw.Flush()
}

func cmdAttach(b *bridge.Bridge, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: trex attach <worker-id>")
	}
	w, err := b.Attach(context.Background(), args[0])
	if err != nil {
		return err
	}
	fmt.Println(bridge.MarshalJSONCompact(map[string]any{
		"id":         w.ID,
		"session_id": w.SessionID,
		"window_id":  w.WindowID,
		"block_id":   w.BlockID,
		"status":     w.Status,
	}))
	return nil
}

func cmdKill(b *bridge.Bridge, args []string) error {
	fs := flag.NewFlagSet("kill", flag.ContinueOnError)
	sessionName := fs.String("session", "", "destroy an entire named Rex session and all its workers")
	server := fs.String("S", "", "remote Rex server host label (with --session)")
	rmWT := fs.Bool("rm-worktree", false, "also remove the worker's git worktree and branch")
	purge := fs.Bool("purge", false, "delete the worker record(s) from state store")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sessionName != "" {
		sid, count, err := b.KillSession(context.Background(), *server, *sessionName, *rmWT, *purge)
		if err != nil {
			return err
		}
		fmt.Println(bridge.MarshalJSONCompact(map[string]any{
			"session":         *sessionName,
			"session_id":      sid,
			"workers_stopped": count,
		}))
		return nil
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: trex kill [--session <name>] [--rm-worktree] [--purge] <worker-id>")
	}
	w, err := b.Kill(context.Background(), fs.Arg(0), *rmWT)
	if err != nil {
		return err
	}
	if *purge {
		_ = b.Store.Delete(w.ID)
	}
	fmt.Println(bridge.MarshalJSONCompact(map[string]any{
		"id":     w.ID,
		"status": w.Status,
	}))
	return nil
}

func cmdHook(st *store.Store, args []string) error {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	harnessName := fs.String("harness", "", "harness name (codex|claude|agy)")
	event := fs.String("event", "", "event name (start|stop|blocked|end)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return hook.Handle(hook.Options{
		Harness: *harnessName,
		Event:   *event,
		Stdin:   os.Stdin,
		Store:   st,
	})
}

func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "show what would be installed without writing files")
	binPath := fs.String("binary", "", "path to trex binary (defaults to current executable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	changes, err := setup.Install(setup.Options{
		BinaryPath: *binPath,
		DryRun:     *dryRun,
	})
	if err != nil {
		return err
	}
	fmt.Println(bridge.MarshalJSONCompact(changes))
	return nil
}

func cmdModels(st *store.Store, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "refresh live catalogs from installed harnesses")
	harnessFilter := fs.String("harness", "", "filter by harness (claude|codex|agy|opencode)")
	resolveQuery := fs.String("resolve", "", "preview how a model query resolves without spawning")
	effort := fs.String("effort", "", "effort override for --resolve")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	entries := catalog.Discover(context.Background(), st.Root, *refresh)
	if *resolveQuery != "" {
		res, err := catalog.Resolve(entries, *harnessFilter, *resolveQuery, *effort, cfg.DefaultEffort, cfg.HarnessPriority)
		if err != nil {
			return err
		}
		fmt.Println(bridge.MarshalJSONCompact(res))
		return nil
	}
	var filtered []catalog.Entry
	hf := strings.ToLower(strings.TrimSpace(*harnessFilter))
	for _, e := range entries {
		if hf != "" && e.Harness != hf {
			continue
		}
		filtered = append(filtered, e)
	}
	if *asJSON {
		fmt.Println(bridge.MarshalJSONCompact(filtered))
		return nil
	}
	if len(filtered) == 0 {
		fmt.Println("No models discovered. Run `trex models --refresh` or verify harness CLIs are installed.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HARNESS\tMODEL\tNAME")
	for _, e := range filtered {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", e.Harness, e.Slug, e.Name)
	}
	return tw.Flush()
}

func cmdAliases(cfg config.Config) error {
	fmt.Println(bridge.MarshalJSONCompact(cfg.Aliases))
	return nil
}

func isStdinPiped() bool {
	st, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (st.Mode() & os.ModeCharDevice) == 0
}

func shortID(id string) string {
	if len(id) <= 14 {
		return id
	}
	return id[len(id)-8:]
}

func printUsage() {
	fmt.Print(`trex — Zero-ACP cross-harness agent orchestrator on top of Rex

Usage:
  trex <command> [flags]

Commands:
  spawn     Launch a worker in any harness/model/effort inside a Rex block
  swarm     Fan out N workers in one named Rex session, wait, and auto-cleanup in 1 call
  send      Send a follow-up prompt to a live or resumable worker
  wait      Block until worker(s) finish using Rex events + hooks (0 polling)
  read      Read compact final result envelope + git diff stat
  diff      Inspect full patch (committed + uncommitted + untracked) from a worker's worktree
  merge     Merge/squash/cherry-pick a worktree branch into main checkout and clean up
  ls        List tracked workers
  attach    Focus live interactive pane or resume native TUI in Rex
  kill      Close a worker's Rex block (and optionally remove its worktree)
  models    Discover live models across installed harnesses or preview --resolve
  setup     Install trex agent skills and Claude/Codex/Agy hooks
  aliases   Show configured model/harness aliases
  hook      Internal fast hook receiver (called by harness Stop/Start hooks)
  version   Print version
`)
}
