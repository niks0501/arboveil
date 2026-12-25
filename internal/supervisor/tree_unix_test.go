//go:build !windows

package supervisor

import (
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// nearMiss is the identity of a process started one tick (Linux) or one second
// after the given one.
func nearMiss(t *testing.T, identity string) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		boot, ticks, _ := strings.Cut(identity, "/")
		n, err := strconv.ParseInt(ticks, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return boot + "/" + strconv.FormatInt(n+1, 10)
	}
	const layout = "Mon Jan 2 15:04:05 2006"
	started, err := time.Parse(layout, identity)
	if err != nil {
		t.Fatal(err)
	}
	return started.Add(time.Second).Format(layout)
}

// Task intent: an orphaned process group is stopped only when its leader is the
// process recorded at launch, so a reused PID is never signalled.
func TestReapOrphansVerifiesStartTime(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	_, identity, err := processIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	stopped := false
	t.Cleanup(func() {
		// Once confirmed gone the number is no longer ours to signal.
		if !stopped && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	for _, o := range []Orphan{
		{PID: pid, Identity: nearMiss(t, identity)},
		{PID: pid, Identity: ""},
		{PID: 0, Identity: identity},
		{PID: 1, Identity: identity},
		{PID: -pid, Identity: identity},
	} {
		if failed, err := ReapOrphans([]Orphan{o}); err != nil || len(failed) != 0 {
			t.Fatalf("%+v: %v, %v", o, failed, err)
		}
		select {
		case <-exited:
			t.Fatalf("signalled a process for %+v", o)
		case <-time.After(200 * time.Millisecond):
		}
	}

	if failed, err := ReapOrphans([]Orphan{{PID: pid, Identity: identity}}); err != nil || len(failed) != 0 {
		t.Fatal(failed, err)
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
	stopped = true

	// A leader that is already gone is neither signalled nor kept for a retry.
	if failed, err := ReapOrphans([]Orphan{{PID: pid, Identity: identity}}); err != nil || len(failed) != 0 {
		t.Fatalf("dead leader: %v, %v", failed, err)
	}
}
