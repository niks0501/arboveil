package gitwt

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v (%s)", err, string(out))
	}
}

// Intent: ARBO-42 Part 1 item 5 - Detect and ListWorktrees fall back to git CLI when fast-path encounters reftable or malformed metadata.
func TestGitFallbackAndReftable(t *testing.T) {
	repo := t.TempDir()
	initTestRepo(t, repo)

	// Add a reftable directory marker so fast-path detects non-loose storage and falls back to git CLI.
	reftableDir := filepath.Join(repo, ".git", "reftable")
	if err := os.MkdirAll(reftableDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Fast-path alone must report GIT_CONTRACT_DRIFT on reftable marker.
	if _, err := DetectFast(repo); err == nil {
		t.Fatalf("expected DetectFast to reject reftable marker and trigger fallback")
	}

	// Detect must succeed by falling back to git CLI.
	info, err := Detect(repo)
	if err != nil {
		t.Fatalf("Detect failed with reftable fallback: %v", err)
	}
	if !PathEqual(info.MainRepoPath, repo) || !info.IsMain {
		t.Fatalf("unexpected fallback Info: %+v", info)
	}

	// ListWorktrees must also succeed via git CLI fallback.
	wts, err := ListWorktrees(repo)
	if err != nil {
		t.Fatalf("ListWorktrees failed with reftable fallback: %v", err)
	}
	if len(wts) == 0 || !PathEqual(wts[0].Path, repo) {
		t.Fatalf("unexpected fallback worktree list: %+v", wts)
	}
}
