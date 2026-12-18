package gitwt

import (
	"os/exec"
	"testing"
)

// Source: ARBO-4 F16 (Detect must succeed in a freshly initialized repository with zero commits, falling back to branch HEAD).
func TestDetectUnbornRepoWithZeroCommits(t *testing.T) {
	repoDir := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, string(out))
	}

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
