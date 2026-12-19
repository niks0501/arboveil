package gitwt

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_AUTHOR_") || strings.HasPrefix(kv, "GIT_COMMITTER_") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env,
		"GIT_AUTHOR_NAME=Arboveil Test",
		"GIT_AUTHOR_EMAIL=test@arboveil.local",
		"GIT_COMMITTER_NAME=Arboveil Test",
		"GIT_COMMITTER_EMAIL=test@arboveil.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// Verifies Detect succeeds in a freshly initialized repository with zero commits, falling back to branch HEAD.
func TestDetectUnbornRepoWithZeroCommits(t *testing.T) {
	repoDir := t.TempDir()
	runGitTest(t, repoDir, "init")

	info, err := Detect(repoDir)
	if err != nil {
		t.Fatalf("Detect failed on freshly initialized repo with 0 commits: %v", err)
	}
	if info.Branch != "HEAD" {
		t.Fatalf("expected fallback branch HEAD, got %q", info.Branch)
	}
	if !info.IsMain {
		t.Fatalf("expected IsMain=true for freshly initialized repo")
	}
	if !PathEqual(info.WorktreePath, repoDir) || !PathEqual(info.MainRepoPath, repoDir) {
		t.Fatalf("unexpected paths: wt=%q main=%q repo=%q", info.WorktreePath, info.MainRepoPath, repoDir)
	}
}

// Verifies CreateWorktree, FindWorktree, HasUnpushedCommits (upstream, remote, and local-only), and RemoveWorktree.
func TestWorktreeLifecycleAndUnpushedDetection(t *testing.T) {
	ctx := context.Background()
	bareDir := t.TempDir()
	runGitTest(t, bareDir, "init", "--bare", "-b", "main")

	repoDir := t.TempDir()
	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "README.md")
	runGitTest(t, repoDir, "commit", "-m", "init")
	runGitTest(t, repoDir, "remote", "add", "origin", bareDir)
	runGitTest(t, repoDir, "push", "-u", "origin", "main")

	wtDir := filepath.Join(t.TempDir(), "wt-feat")
	created, err := CreateWorktree(ctx, repoDir, "feat/launcher", wtDir, "")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	if created.Branch != "feat/launcher" || created.IsMain {
		t.Fatalf("unexpected created worktree info: %+v", created)
	}

	found, err := FindWorktree(repoDir, "feat/launcher")
	if err != nil || !PathEqual(found.WorktreePath, wtDir) {
		t.Fatalf("FindWorktree failed: err=%v found=%+v", err, found)
	}

	unpushed, err := HasUnpushedCommits(ctx, wtDir, "feat/launcher")
	if err != nil || unpushed {
		t.Fatalf("fresh branch from pushed main should not report unpushed commits: unpushed=%v err=%v", unpushed, err)
	}

	if err := os.WriteFile(filepath.Join(wtDir, "feature.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wtDir, "add", "feature.txt")
	runGitTest(t, wtDir, "commit", "-m", "unpushed commit")

	unpushed, err = HasUnpushedCommits(ctx, wtDir, "feat/launcher")
	if err != nil || !unpushed {
		t.Fatalf("expected HasUnpushedCommits=true before push, got unpushed=%v err=%v", unpushed, err)
	}

	runGitTest(t, wtDir, "push", "-u", "origin", "feat/launcher")
	unpushed, err = HasUnpushedCommits(ctx, wtDir, "feat/launcher")
	if err != nil || unpushed {
		t.Fatalf("expected HasUnpushedCommits=false after push, got unpushed=%v err=%v", unpushed, err)
	}

	if err := RemoveWorktree(ctx, repoDir, wtDir, false); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}
	if _, err := FindWorktree(repoDir, "feat/launcher"); err == nil {
		t.Fatalf("expected FindWorktree to fail after RemoveWorktree")
	}
}

// The background dirty check must not rewrite the index, because holding index.lock broke a concurrent git switch.
func TestIsDirtyLeavesIndexUnwritten(t *testing.T) {
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-b", "main")
	runGitTest(t, dir, "config", "user.name", "Arboveil Test")
	runGitTest(t, dir, "config", "user.email", "test@arboveil.local")
	file := filepath.Join(dir, "tracked.txt")
	if err := os.WriteFile(file, []byte("content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "tracked.txt")
	runGitTest(t, dir, "commit", "-m", "initial")
	earlier := time.Now().Add(-time.Hour)
	if err := os.Chtimes(file, earlier, earlier); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	dirty, err := IsDirty(context.Background(), dir)
	if err != nil {
		t.Fatalf("IsDirty failed: %v", err)
	}
	if dirty {
		t.Fatal("unchanged content reported dirty")
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("IsDirty rewrote the git index")
	}
}

// A failed Git status or commit-history check must return an error so unforced removal cannot treat unknown state as safe.
func TestGitSafetyChecksReturnErrorWhenGitFails(t *testing.T) {
	ctx := context.Background()
	bareDir := t.TempDir()
	runGitTest(t, bareDir, "init", "--bare", "-b", "main")

	repoDir := t.TempDir()
	runGitTest(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "README.md")
	runGitTest(t, repoDir, "commit", "-m", "init")
	runGitTest(t, repoDir, "remote", "add", "origin", bareDir)
	runGitTest(t, repoDir, "push", "-u", "origin", "main")

	wtDir := filepath.Join(t.TempDir(), "wt-corrupt-index")
	if _, err := CreateWorktree(ctx, repoDir, "feat/corrupt-index", wtDir, ""); err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "local-edit.txt"), []byte("unsaved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDir, err := pointer(filepath.Join(wtDir, ".git"), "gitdir: ")
	if err != nil {
		t.Fatalf("read worktree gitdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("CORRUPT-INDEX"), 0o644); err != nil {
		t.Fatalf("corrupt worktree index: %v", err)
	}

	dirty, err := IsDirty(ctx, wtDir)
	if err == nil {
		t.Fatalf("expected IsDirty error on corrupt worktree index, got dirty=%v err=nil", dirty)
	}
	unpushed, err := HasUnpushedCommits(ctx, wtDir, "feat/corrupt-index")
	if err != nil || unpushed {
		t.Fatalf("expected pushed branch commit check to succeed despite corrupt index, got unpushed=%v err=%v", unpushed, err)
	}

	nonGitDir := t.TempDir()
	if unpushed, err := HasUnpushedCommits(ctx, nonGitDir, "feat/missing-git"); err == nil {
		t.Fatalf("expected HasUnpushedCommits error outside a git repo, got unpushed=%v err=nil", unpushed)
	}

	unbornRepo := t.TempDir()
	runGitTest(t, unbornRepo, "init", "-b", "trunk")
	if unpushed, err := HasUnpushedCommits(ctx, unbornRepo, "HEAD"); err == nil {
		t.Fatalf("expected HasUnpushedCommits error on unborn HEAD without remotes, got unpushed=%v err=nil", unpushed)
	}
}
