//go:build !windows

package supervisor

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Task intent: an orphaned process group is stopped only when its leader still
// has the recorded start time, so a reused PID is never signalled.
func TestReapOrphansVerifiesStartTime(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC()
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })

	for _, recorded := range []string{
		started.Add(-time.Hour).Format(time.RFC3339Nano),
		started.Add(time.Hour).Format(time.RFC3339Nano),
		"not a time",
	} {
		if err := ReapOrphans([]Orphan{{PID: pid, StartedAt: recorded}}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-exited:
			t.Fatalf("signalled a process recorded as started at %q", recorded)
		case <-time.After(200 * time.Millisecond):
		}
	}

	if err := ReapOrphans([]Orphan{{PID: pid, StartedAt: started.Format(time.RFC3339Nano)}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("matching orphan survived")
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(-pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatal("orphan's child survived")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
