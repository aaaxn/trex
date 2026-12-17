package setup

const SkillMarkdown = `---
name: trex
description: Spawn, message, wait on, and inspect cross-harness subagents or swarms (Codex, Claude Code, Antigravity, OpenCode) in any model/effort inside Rex terminal panes.
---

# trex

Cross-harness orchestration in Rex. Call ` + "`trex`" + ` directly (no ` + "`export PATH`" + `).
Defaults enforced by ` + "`trex`" + `: native harness for each model (override only with ` + "`--harness`" + ` or ` + "`model@harness`" + `), ` + "`high`" + ` effort, full-access mode, recursion guard (` + "`TREX_DEPTH=1`" + `).

## Commands

` + "```sh" + `
# Multi-agent swarm in 1 call (named Rex session + parallel wait + auto-cleanup)
trex swarm --session "research: llms" --model "deepseek flash" --count 2 --prompt "..."
trex swarm --session "review" --models "deepseek flash,opus@agy" --brief-file brief.md --json-schema schema.json
trex swarm --session "parallel-fix" --model "sonnet" --worktree "Fix module A" "Fix module B"

# Single worker (add --oneshot for headless, --worktree for isolated branch, -S host for remote)
trex spawn --model "opus" --layout split --side right --prompt "..."
trex spawn --model "opus" --harness agy --effort medium --wait --prompt "..."

# Wait (never poll read), follow-up, inspect, takeover, finish worktree, cleanup
trex wait --session "name" --cleanup   # or: trex wait --all --cleanup
trex send <id> "follow-up..."
trex read <id>
trex diff <id> [--stat]
trex merge <id> [--strategy merge|squash|cherry-pick]
trex attach <id>
trex kill <id> --purge                 # or: trex kill --session "name" --purge
trex models [--refresh] [--resolve "query"]
` + "```" + `

## Rules
1. Use ` + "`trex swarm`" + ` for 2+ workers (1 call, auto-closes session when done). Add ` + "`--json-schema`" + ` (file or inline JSON) when you want typed ` + "`output_json`" + `.
2. **Concurrency:** Omit ` + "`--concurrency`" + ` for normal swarms (runs all simultaneously for speed). For large batches (e.g., 15+ or 100 agents), you choose a sensible ` + "`--concurrency N`" + ` (e.g., 8-16 headless, 4-8 interactive) unless the user asks for all at once.
3. Always close finished tabs/sessions (` + "`--cleanup`" + `, ` + "`trex merge`" + `, or ` + "`trex kill --purge`" + `) unless asked to keep them open.
4. Never call ` + "`trex models`" + ` before spawning unless a spawn fails or the user asks to list models.
5. As a child worker (` + "`TREX_DEPTH>=1`" + `), do the work yourself; do not spawn sub-workers.
`
