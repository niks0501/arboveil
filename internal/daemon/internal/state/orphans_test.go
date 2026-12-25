package state

import (
	"context"
	"testing"
)

// Intent: a service a daemon could not stop is still there for the next one,
// after its service row is gone.
func TestQueuedOrphansOutliveServiceRows(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wt := t.TempDir()
	if _, err := store.UpsertWorktree(context.Background(), WorktreeRecord{WorktreePath: wt, Project: "p", Slug: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertService(ServiceRecord{WorktreePath: wt, Name: "api", PID: 4242, Identity: "boot/77"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.QueueOrphans(); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteServices(wt); err != nil {
		t.Fatal(err)
	}
	queued, err := store.QueueOrphans()
	if err != nil || len(queued) != 1 || queued[0] != (Process{PID: 4242, Identity: "boot/77"}) {
		t.Fatalf("queued %+v, %v", queued, err)
	}
	if err := store.ForgetOrphan(queued[0]); err != nil {
		t.Fatal(err)
	}
	if queued, err := store.QueueOrphans(); err != nil || len(queued) != 0 {
		t.Fatalf("forgotten orphan returned: %+v, %v", queued, err)
	}
}
