//go:build windows

package supervisor

import (
	"errors"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
	"golang.org/x/sys/windows"
)

// Regression for ARBO-15: StopWorktree must surface real Win32 Job Object termination errors and preserve the group for retry.
func TestStopWorktreeReturnsRealTerminateError(t *testing.T) {
	job, err := newWorktreeJob()
	if err != nil {
		t.Fatalf("newWorktreeJob failed: %v", err)
	}

	// Duplicate with JOB_OBJECT_QUERY (0x0004) only so TerminateJobObject genuinely fails with ERROR_ACCESS_DENIED.
	const jobObjectQuery = 0x0004
	var readOnly windows.Handle
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, job.handle, self, &readOnly, jobObjectQuery, false, windows.DUPLICATE_CLOSE_SOURCE); err != nil {
		_ = windows.CloseHandle(job.handle)
		t.Fatalf("DuplicateHandle failed: %v", err)
	}
	job.handle = readOnly
	t.Cleanup(func() {
		job.mu.Lock()
		h := job.handle
		job.handle = 0
		job.closed = true
		job.mu.Unlock()
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
	})

	mgr := NewManager(redact.NewMasker())
	const wtKey = `C:\temp\wt-stop-error`
	mgr.mu.Lock()
	mgr.groups[wtKey] = &worktreeGroup{
		worktreeKey: wtKey,
		job:         job,
		services:    map[string]*runningService{"api": {name: "api", port: 19001}},
	}
	mgr.reservedPorts[19001] = struct{}{}
	mgr.mu.Unlock()

	err = mgr.StopWorktree(wtKey)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("expected ERROR_ACCESS_DENIED from StopWorktree, got %v", err)
	}

	mgr.mu.Lock()
	_, keptGroup := mgr.groups[wtKey]
	_, keptPort := mgr.reservedPorts[19001]
	mgr.mu.Unlock()
	if !keptGroup || !keptPort {
		t.Fatalf("expected failed StopWorktree to retain group=%v and reservedPort=%v", keptGroup, keptPort)
	}

	if retryErr := mgr.StopWorktree(wtKey); !errors.Is(retryErr, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("expected retry StopWorktree to still return ERROR_ACCESS_DENIED, got %v", retryErr)
	}
}
