package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/daemon/internal/state"
)

// An explicit refresh must supersede a background check that started before the request.
func TestExplicitGitRefreshCancelsBackground(t *testing.T) {
	root := t.TempDir()
	git := exec.Command("git", "init", "-b", "main")
	git.Dir = root
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("initialize worktree: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, "preview.html"), []byte("<h1>Checkout preview</h1>\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	bg, cancelBackground := context.WithCancel(t.Context())
	d := &Daemon{}
	item := Item{WorktreeRecord: state.WorktreeRecord{WorktreePath: root, MainRepoPath: root, Branch: "main"}}
	snap := &d.session(root).git
	snap.branch, snap.at = "main", time.Now().Add(-2*time.Second)
	snap.checking, snap.cancelBackground = make(chan struct{}), cancelBackground
	previous := snap.at
	finished := make(chan struct{})
	go func(prior Item) {
		defer close(finished)
		// Pause the already-claimed slot until Git would observe cancellation.
		<-bg.Done()
		snap.update(bg, prior, false)
	}(item)
	defer func() { cancelBackground(); <-finished }()

	d.checkGit(ctx, &item, true)
	if bg.Err() != context.Canceled {
		t.Fatal("explicit refresh did not cancel the in-flight background check")
	}
	if !item.Checked.After(previous) || !item.Dirty {
		t.Fatalf("explicit Git check did not report the new file: %+v", item)
	}
}

// A failed dirty check must leave git_checked_at unset instead of recording a clean snapshot.
func TestGitRefreshLeavesUncheckedWhenDirtyCheckFails(t *testing.T) {
	root := t.TempDir()
	git := exec.Command("git", "init", "-b", "main")
	git.Dir = root
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("initialize worktree: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "index"), []byte("CORRUPT-INDEX"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := &Daemon{}
	item := Item{WorktreeRecord: state.WorktreeRecord{WorktreePath: root, MainRepoPath: root, Branch: "main"}}
	d.checkGit(t.Context(), &item, true)
	if !item.Checked.IsZero() {
		t.Fatalf("failed dirty check must not stamp git_checked_at: %+v", item)
	}
}
