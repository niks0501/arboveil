//go:build !windows

package supervisor

import (
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
)

// Regression for ARBO-15: POSIX WorktreeJob.Terminate must reject invalid process groups instead of signaling -1 and returning nil.
func TestStopWorktreeRejectsInvalidPGID(t *testing.T) {
	mgr := NewManager(redact.NewMasker())
	const wtKey = "/tmp/wt-invalid-pgid"
	mgr.mu.Lock()
	mgr.groups[wtKey] = &worktreeGroup{
		worktreeKey: wtKey,
		job:         &WorktreeJob{pgids: []int{1}},
		services:    map[string]*runningService{"api": {name: "api", port: 19001}},
	}
	mgr.reservedPorts[19001] = struct{}{}
	mgr.mu.Unlock()

	err := mgr.StopWorktree(wtKey)
	if err == nil || !strings.Contains(err.Error(), "invalid process group") {
		t.Fatalf("expected invalid process group error, got %v", err)
	}

	mgr.mu.Lock()
	_, keptGroup := mgr.groups[wtKey]
	_, keptPort := mgr.reservedPorts[19001]
	mgr.mu.Unlock()
	if !keptGroup || !keptPort {
		t.Fatalf("expected failed StopWorktree to retain group=%v and reservedPort=%v", keptGroup, keptPort)
	}
}
