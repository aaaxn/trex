# trex

Zero-ACP, token-efficient cross-harness agent orchestrator built natively on top of the [Rex](https://www.superlogical.com/rex/docs/what-is-rex) terminal multiplexer.

Any coding agent running inside Rex (**Antigravity**, **Claude Code**, **Codex**, **OpenCode**) can spawn, fan out swarms, message, wait on, diff, merge, and take over subagents in **any model and reasoning effort** — locally or across remote Rex hosts (`-S <host>`) — as real Rex panes/tabs.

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

## Highlights

* **Zero ACP / Zero SDK bloat:** Single ~4 MB static Go binary driving native CLIs inside real Rex blocks.
* **Dynamic live model catalog + fuzzy routing:** Zero hardcoded model slugs. Pass `--model "deepseek flash"` or `--model "opus"` and `trex` resolves the exact slug from live harness catalogs, routing every model to its **native harness** by default (override with `--harness` or `model@harness`) and **`high` reasoning effort** by default.
* **1-call deterministic swarms (`trex swarm`):** Fan out homogeneous (`--model ... --count N`) or heterogeneous (`--models "a,b@harness"`) workers into one named Rex session (unlimited parallelism by default, optional `--concurrency N` for large batches, optional `--json-schema` returning typed `output_json`), wait via `rex events` + hooks, and auto-close the session when results arrive.
* **Zero screen-scraping:** Native `Stop` hooks + JSONL transcript extraction + OSC 7501 status return compact summaries + `git diff --stat`.
* **Recursion guard (`TREX_DEPTH`):** Spawned workers cannot spawn runaway grandchildren unless their parent explicitly grants `--allow-nested`.
* **Worktree finish loop (`trex diff` & `trex merge`):** Edit safely in parallel with `--worktree`, inspect full committed + uncommitted + untracked patches with `trex diff <id>`, and merge + clean up the worktree/branch/pane in one command with `trex merge <id>`.

## Build & Install

```sh
go build -o bin/trex ./cmd/trex
ln -sf "$PWD/bin/trex" ~/.local/bin/trex
trex setup
```

## Quick Usage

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
