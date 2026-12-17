package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "app.txt")
	run("commit", "-m", "initial")
	return dir
}

func TestWorktreeDiffAndMergeStrategies(t *testing.T) {
	repo := initTestRepo(t)
	wt, err := Create(repo, "worker-1", "HEAD")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = Remove(wt.RepoRoot, wt.WorktreePath, wt.Branch) }()

	// Edit a tracked file and create a new untracked file without committing.
	if err := os.WriteFile(filepath.Join(wt.WorktreePath, "app.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.WorktreePath, "new.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	diffRes, err := FullDiff(wt.WorktreePath, wt.BaseSHA, wt.Branch, false)
	if err != nil {
		t.Fatalf("FullDiff failed: %v", err)
	}
	if !strings.Contains(diffRes.Patch, "+line2") || !strings.Contains(diffRes.Patch, "+hello world") {
		t.Fatalf("expected tracked and untracked changes in patch, got:\n%s", diffRes.Patch)
	}

	// Merge (auto-commits pending edits onto worker branch and merges into main checkout).
	mergeRes, err := Merge(wt.RepoRoot, wt.WorktreePath, wt.Branch, wt.BaseSHA, "worker-1", "merge", false)
	if err != nil {
		t.Fatalf("Merge failed: %v", err)
	}
	if !mergeRes.AutoCommitted || !mergeRes.Merged {
		t.Fatalf("expected AutoCommitted=true, Merged=true; got %+v", mergeRes)
	}

	// Verify both files landed in main checkout.
	gotNew, err := os.ReadFile(filepath.Join(repo, "new.txt"))
	if err != nil || strings.TrimSpace(string(gotNew)) != "hello world" {
		t.Fatalf("expected new.txt in main checkout, got %q (err=%v)", string(gotNew), err)
	}
	if err := Remove(wt.RepoRoot, wt.WorktreePath, wt.Branch); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if _, err := os.Stat(wt.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists after Remove")
	}
}

func TestWorktreeMergeAbortsCleanlyOnConflict(t *testing.T) {
	repo := initTestRepo(t)
	wt, err := Create(repo, "worker-conflict", "HEAD")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	defer func() { _ = Remove(wt.RepoRoot, wt.WorktreePath, wt.Branch) }()

	// Conflicting edit on main checkout.
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("main-change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "app.txt"}, {"commit", "-m", "main edit"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}

	// Conflicting edit on worktree.
	if err := os.WriteFile(filepath.Join(wt.WorktreePath, "app.txt"), []byte("worker-change\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Merge(wt.RepoRoot, wt.WorktreePath, wt.Branch, wt.BaseSHA, "worker-conflict", "merge", false); err == nil {
		t.Fatalf("expected merge conflict error, got nil")
	}

	// Main checkout must stay clean (merge aborted cleanly).
	status, err := gitOut(repo, "status", "--porcelain")
	if err != nil || status != "" {
		t.Fatalf("expected clean repo after conflict abort, got status=%q (err=%v)", status, err)
	}
}
