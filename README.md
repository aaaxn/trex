# trex

`trex` is a cross-harness agent orchestrator built on the [Rex](https://www.superlogical.com/rex/docs/what-is-rex) terminal multiplexer.

An agent running in Rex (Antigravity, Claude Code, Codex, or OpenCode) can spawn subagents and swarms in any model and reasoning effort, message them, wait for results, diff and merge their changes, or hand panes back to you. Workers run as real Rex tabs or splits, either locally or on remote Rex hosts (`-S <host>`).

## Architecture

```mermaid
flowchart LR
    P["Parent Agent Pane<br/>($REX_BLOCK • CLI + tiny Skill)"]
    T["trex (4 MB Static Go Binary)<br/>Live Catalog • Fuzzy Router • Hooks"]
    R["Rex Server (Local / -S host)<br/>Named Sessions • Tabs • Detached Blocks • OSC 7501"]
    W["Real Harness Panes<br/>codex • claude • agy • opencode"]
    U["Human (Rex Desktop / iOS)<br/>Watch live or take over typing"]

    P -- "trex swarm / spawn / wait --cleanup" --> T
    T -- "Rex Control API" --> R --> W
    W -- "Stop / Start Hooks (JSONL summary + OSC 7501)" --> T
    T -- "Compact JSON envelope (0 screen-scraping)" --> P
    U -. "Click pane anytime" .-> W
```

## What it does

`trex` is a ~4 MB static Go binary that runs each harness CLI directly inside Rex blocks, with no ACP layer or provider SDKs.

* Model routing is live and fuzzy. `trex` reads catalogs from your installed harnesses, so `--model "deepseek flash"` or `--model "opus"` resolves to the current slug automatically. Each model defaults to its native harness (override with `--harness` or `model@harness`) and `high` reasoning effort.
* `trex swarm` runs homogeneous (`--model ... --count N`) or mixed (`--models "a,b@harness"`) workers inside one named Rex session, waits on `rex events` and hooks, and closes the session once results return. All workers run at the same time by default; pass `--concurrency N` to cap active slots on large batches, or `--json-schema` to parse results into `output_json`.
* Results come from native `Stop` hooks, JSONL transcripts, and OSC 7501 status events, which return a compact summary and `git diff --stat`.
* `TREX_DEPTH` stops spawned workers from launching sub-workers unless the parent passed `--allow-nested`.
* `--worktree` gives each worker its own branch. `trex diff <id>` prints committed, uncommitted, and untracked changes, and `trex merge <id>` merges the branch back while removing the worktree, branch, and pane.

## Build and install

```sh
go build -o bin/trex ./cmd/trex
ln -sf "$PWD/bin/trex" ~/.local/bin/trex
trex setup
```

## Quick usage

```sh
# 1-call multi-agent swarm (named Rex session + parallel wait + auto-cleanup)
trex swarm --session "research: llms" --model "deepseek flash" --count 2 --prompt "Compare attention variants"
trex swarm --session "review" --models "deepseek flash,opus@agy" --brief-file brief.md

# Parallel coding with isolated git worktrees -> diff -> merge + cleanup
trex swarm --session "parallel-fix" --model "sonnet" --worktree "Fix auth" "Fix caching"
trex diff w1
trex merge w1

# Single worker, follow-up, human takeover, or live model discovery
trex spawn --model "opus" --layout split --side right --prompt "Refactor middleware"
trex send <id> "Add edge-case tests"
trex attach <id>
trex models --resolve "deepseek flash"
```
