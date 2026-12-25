package cli

import (
	"testing"
)

// Intent: f-guard-hook-untested - safety guards (fallback_safe=false) must never fail open in hook error handling.
func TestHookShouldFailOpenGuards(t *testing.T) {
	guards := []string{
		"LIVE_KEY_BLOCKED",
		"LEASE_CHANGED",
		"LEASE_REPLACE_FAILED",
		"WORKTREE_DIRTY",
		"WORKTREE_UNPUSHED_COMMITS",
		"WORKTREE_REMOVE_FAILED",
		"WORKTREE_GIT_CHECK_FAILED",
		"DEP_UNLINK_FAILED",
		"DEP_UNSAFE_TARGET",
		"MIGRATION_STILL_RUNNING",
		"SERVICE_STOP_FAILED",
	}
	for _, code := range guards {
		if hookShouldFailOpen(code, true) {
			t.Errorf("hookShouldFailOpen(%q, true) = true, want false (safety guards must never fail open)", code)
		}
		if hookShouldFailOpen(code, false) {
			t.Errorf("hookShouldFailOpen(%q, false) = true, want false", code)
		}
	}

	failOpenCodes := []string{"HOOK_PAYLOAD_DRIFT", "HOOK_PAYLOAD_INVALID", "HOOK_PANIC", "HOOK_TIMEOUT", "DAEMON_START_TIMEOUT", "STARTUP_FAILED"}
	for _, code := range failOpenCodes {
		if !hookShouldFailOpen(code, true) {
			t.Errorf("hookShouldFailOpen(%q, true) = false, want true", code)
		}
		if hookShouldFailOpen(code, false) {
			t.Errorf("hookShouldFailOpen(%q, false) = true, want false when failOpen=false", code)
		}
	}
}
