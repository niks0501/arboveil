package supervisor

import (
	"errors"
	"testing"
)

// Task intent: a migration stays reported until its shell has exited, though
// an earlier try already closed its job.
func TestStillRunningWaitsForItsShell(t *testing.T) {
	job, err := newWorktreeJob()
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	running := &StillRunning{job, exited, errors.New("its shell did not exit")}
	for range 2 {
		if running.Stop() == nil {
			t.Fatal("reported stopped before its shell exited")
		}
	}
	close(exited)
	if err := running.Stop(); err != nil {
		t.Fatal(err)
	}
}
