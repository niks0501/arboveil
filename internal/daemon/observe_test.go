package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
)

// Intent: a daemon too old to filter or wait is refused, rather than answering
// with everything at once as if it had.
func TestOlderDaemonRefusesFiltersAndWait(t *testing.T) {
	// The release before this one wrote protocol 2.
	c := &Client{meta: Meta{ControlAddr: "127.0.0.1:1", Protocol: 2}, http: &http.Client{}}
	for _, f := range []Filter{{Grep: "cart"}, {Wait: time.Second}} {
		_, _, err := c.Logs(context.Background(), "wt", "", 100, false, f)
		if err == nil || aperr.From(err).Code != "DAEMON_OUTDATED" {
			t.Errorf("%+v: %v", f, err)
		}
	}
}

// Bug: cleanup returned while a background Git check was still in the checkout,
// so "wt rm" right after "ls" failed on Windows with "Permission denied".
func TestCleanupWaitsForTheBackgroundGitCheck(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup"}}
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	lease := mustLease(t, d, wt.WorktreePath)

	// A background check that has claimed the checkout and has not ended.
	check, cancel := context.WithCancel(t.Context())
	defer cancel()
	snap := &d.session(wt.WorktreePath).git
	snap.Lock()
	snap.checking, snap.cancelBackground = make(chan struct{}), cancel
	snap.Unlock()

	removed := make(chan error, 1)
	go func() {
		_, err := d.remove(t.Context(), *lease, false)
		removed <- err
	}()
	select {
	case <-check.Done():
	case err := <-removed:
		t.Fatalf("cleanup ended without cancelling the check: %v", err)
	}
	select {
	case err := <-removed:
		t.Fatalf("cleanup ended before the check did: %v", err)
	case <-time.After(time.Second):
	}
	snap.update(check, Item{WorktreeRecord: *lease}, false)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
}
