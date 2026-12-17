package worktree

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Info describes a created git worktree.
type Info struct {
	RepoRoot     string
	WorktreePath string
	Branch       string
	BaseSHA      string
}

// DiffResult holds the full patch and metadata for a worker's worktree changes.
type DiffResult struct {
	WorktreePath   string   `json:"worktree_path"`
	Branch         string   `json:"branch,omitempty"`
	BaseSHA        string   `json:"base_sha,omitempty"`
	Stat           string   `json:"stat,omitempty"`
	Patch          string   `json:"patch,omitempty"`
	UntrackedFiles []string `json:"untracked_files,omitempty"`
}

// MergeResult summarizes merging a worker's worktree branch back into RepoRoot.
type MergeResult struct {
	RepoRoot      string `json:"repo_root"`
	Branch        string `json:"branch"`
	Strategy      string `json:"strategy"`
	AutoCommitted bool   `json:"auto_committed"`
	Merged        bool   `json:"merged"`
	NothingToDo   bool   `json:"nothing_to_do,omitempty"`
	Summary       string `json:"summary,omitempty"`
}

// Create provisions an isolated git worktree for a worker off HEAD (or baseRef).
func Create(cwd, workerID, baseRef string) (*Info, error) {
	repoRoot, err := gitOut(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not a git repository (%s): %w", cwd, err)
	}
	if strings.TrimSpace(baseRef) == "" {
		baseRef = "HEAD"
	}
	baseSHA, err := gitOut(repoRoot, "rev-parse", baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base ref %q: %w", baseRef, err)
	}
	wtBase := filepath.Join(filepath.Dir(repoRoot), ".trex-worktrees", filepath.Base(repoRoot))
	if err := os.MkdirAll(wtBase, 0o755); err != nil {
		return nil, err
	}
	wtPath := filepath.Join(wtBase, workerID)
	branch := "trex/" + workerID

	if _, err := gitOut(repoRoot, "worktree", "add", "-b", branch, wtPath, baseSHA); err != nil {
		return nil, fmt.Errorf("git worktree add: %w", err)
	}
	return &Info{
		RepoRoot:     repoRoot,
		WorktreePath: wtPath,
		Branch:       branch,
		BaseSHA:      baseSHA,
	}, nil
}

// Remove cleans up a git worktree and optionally deletes its branch.
func Remove(repoRoot, wtPath, branch string) error {
	if repoRoot == "" || wtPath == "" {
		return nil
	}
	_, err := gitOut(repoRoot, "worktree", "remove", "--force", wtPath)
	if branch != "" {
		_, _ = gitOut(repoRoot, "branch", "-D", branch)
	}
	return err
}

// DiffSummary returns a compact `git diff --stat` and list of modified/untracked files.
func DiffSummary(cwd string) (string, []string) {
	if cwd == "" {
		return "", nil
	}
	if _, err := gitOut(cwd, "rev-parse", "--is-inside-work-tree"); err != nil {
		return "", nil
	}
	stat, _ := gitOut(cwd, "diff", "--stat", "HEAD")
	statusOut, _ := gitOut(cwd, "status", "--porcelain")
	var files []string
	for _, line := range strings.Split(statusOut, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 3 {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			files = append(files, parts[len(parts)-1])
		}
	}
	return strings.TrimSpace(stat), files
}

// FullDiff returns the complete diff (committed since baseSHA + unstaged + untracked files)
// inside a worker's checkout or worktree.
func FullDiff(cwd, baseSHA, branch string, statOnly bool) (*DiffResult, error) {
	if cwd == "" {
		return nil, fmt.Errorf("working directory is empty")
	}
	if _, err := gitOut(cwd, "rev-parse", "--is-inside-work-tree"); err != nil {
		return nil, fmt.Errorf("not a git worktree (%s): %w", cwd, err)
	}
	ref := strings.TrimSpace(baseSHA)
	if ref == "" {
		ref = "HEAD"
	}

	stat, _ := gitOut(cwd, "diff", "--stat", ref)
	untrackedRaw, _ := gitOut(cwd, "ls-files", "--others", "--exclude-standard")
	var untracked []string
	for _, line := range strings.Split(untrackedRaw, "\n") {
		if f := strings.TrimSpace(line); f != "" {
			untracked = append(untracked, f)
		}
	}

	res := &DiffResult{
		WorktreePath:   cwd,
		Branch:         branch,
		BaseSHA:        ref,
		Stat:           stat,
		UntrackedFiles: untracked,
	}
	if statOnly {
		return res, nil
	}

	var sections []string
	if patch, err := gitOut(cwd, "diff", ref); err == nil && patch != "" {
		sections = append(sections, patch)
	}
	// Include newly created untracked files as unified diff blocks via `git diff --no-index`.
	for _, f := range untracked {
		full := filepath.Join(cwd, f)
		if p := untrackedFilePatch(cwd, f, full); p != "" {
			sections = append(sections, p)
		}
	}
	res.Patch = strings.Join(sections, "\n")
	return res, nil
}

// Merge integrates a worker's worktree branch back into repoRoot using strategy:
// "merge" (default, fast-forward if possible), "squash", or "cherry-pick".
// Pending uncommitted/untracked edits in wtPath are auto-committed onto branch unless noAutoCommit is true.
func Merge(repoRoot, wtPath, branch, baseSHA, workerID, strategy string, noAutoCommit bool) (*MergeResult, error) {
	if repoRoot == "" || wtPath == "" || branch == "" {
		return nil, fmt.Errorf("worker %s was not launched with --worktree (no isolated branch to merge)", workerID)
	}
	if strategy == "" {
		strategy = "merge"
	}
	switch strategy {
	case "merge", "squash", "cherry-pick":
	default:
		return nil, fmt.Errorf("unsupported merge strategy %q (use merge, squash, or cherry-pick)", strategy)
	}

	// Refuse if main checkout has dirty tracked changes that could clash.
	if dirty, err := gitOut(repoRoot, "status", "--porcelain", "--untracked-files=no"); err == nil && dirty != "" {
		return nil, fmt.Errorf("main checkout %s has uncommitted tracked changes; commit or stash them before merging %s", repoRoot, branch)
	}

	res := &MergeResult{
		RepoRoot: repoRoot,
		Branch:   branch,
		Strategy: strategy,
	}

	// 1. Auto-commit pending worktree edits/untracked files onto the worker branch.
	statusOut, err := gitOut(wtPath, "status", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("inspect worktree status: %w", err)
	}
	if statusOut != "" {
		if noAutoCommit {
			return nil, fmt.Errorf("worktree %s has uncommitted changes (re-run without --no-auto-commit or commit inside the worktree)", wtPath)
		}
		if _, err := gitOut(wtPath, "add", "-A"); err != nil {
			return nil, fmt.Errorf("git add in worktree: %w", err)
		}
		msg := fmt.Sprintf("trex: changes from %s", workerID)
		if _, err := gitOut(wtPath, "commit", "-m", msg); err != nil {
			return nil, fmt.Errorf("git commit in worktree: %w", err)
		}
		res.AutoCommitted = true
	}

	// 2. Check whether branch actually has commits ahead of repoRoot HEAD.
	commitsRaw, err := gitOut(repoRoot, "rev-list", "--reverse", "HEAD.."+branch)
	if err != nil {
		return nil, fmt.Errorf("check commits ahead: %w", err)
	}
	commits := nonEmptyLines(commitsRaw)
	if len(commits) == 0 {
		res.NothingToDo = true
		res.Summary = "No new changes to merge."
		return res, nil
	}

	// 3. Apply changes cleanly into repoRoot (aborting cleanly on any conflict).
	switch strategy {
	case "merge":
		out, err := gitOut(repoRoot, "merge", "--no-edit", branch)
		if err != nil {
			_, _ = gitOut(repoRoot, "merge", "--abort")
			return nil, fmt.Errorf("merge conflict merging %s into %s (aborted cleanly): %w", branch, repoRoot, err)
		}
		res.Merged = true
		res.Summary = out

	case "squash":
		out, err := gitOut(repoRoot, "merge", "--squash", branch)
		if err != nil {
			_, _ = gitOut(repoRoot, "reset", "--merge")
			return nil, fmt.Errorf("squash conflict merging %s into %s (aborted cleanly): %w", branch, repoRoot, err)
		}
		msg := fmt.Sprintf("trex: squash %s", workerID)
		commitOut, err := gitOut(repoRoot, "commit", "-m", msg)
		if err != nil {
			return nil, fmt.Errorf("commit squashed merge: %w", err)
		}
		res.Merged = true
		res.Summary = strings.TrimSpace(out + "\n" + commitOut)

	case "cherry-pick":
		args := append([]string{"cherry-pick"}, commits...)
		out, err := gitOut(repoRoot, args...)
		if err != nil {
			_, _ = gitOut(repoRoot, "cherry-pick", "--abort")
			return nil, fmt.Errorf("cherry-pick conflict for %s (aborted cleanly): %w", branch, err)
		}
		res.Merged = true
		res.Summary = out
	}

	_ = baseSHA
	return res, nil
}

func untrackedFilePatch(cwd, relPath, absPath string) string {
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() || info.Size() > 512*1024 {
		return fmt.Sprintf("--- /dev/null\n+++ b/%s\n@@ (untracked file, %d bytes) @@", relPath, infoSize(info))
	}
	cmd := exec.Command("git", "diff", "--no-index", "--", "/dev/null", relPath)
	cmd.Dir = cwd
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// git diff --no-index exits 1 when differences exist, which is expected.
	_ = cmd.Run()
	return strings.TrimSpace(stdout.String())
}

func infoSize(info os.FileInfo) int64 {
	if info == nil {
		return 0
	}
	return info.Size()
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
