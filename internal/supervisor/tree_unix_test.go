//go:build !windows

package supervisor

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// nearMiss is the identity of a process started one tick (Linux) or one
// microsecond (macOS) after the given one.
func nearMiss(t *testing.T, identity string) string {
	t.Helper()
	at := strings.LastIndexAny(identity, "/.")
	n, err := strconv.ParseInt(identity[at+1:], 10, 64)
	if at < 0 || err != nil {
		t.Fatalf("identity %q: %v", identity, err)
	}
	return identity[:at+1] + fmt.Sprintf("%0*d", len(identity)-at-1, n+1)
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
	started, err := readProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	identity := started.identity
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		if pid > 1 && ProcessIdentity(pid) == identity {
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
	// A leader that is already gone is neither signalled nor kept for a retry.
	if failed, err := ReapOrphans([]Orphan{{PID: pid, Identity: identity}}); err != nil || len(failed) != 0 {
		t.Fatalf("dead leader: %v, %v", failed, err)
	}
}

// Task intent: a new daemon stops orphans inside its startup deadline, however
// many of them ignore SIGTERM.
func TestReapOrphansSharesOneGrace(t *testing.T) {
	var orphans []Orphan
	var ended []chan struct{}
	for range 4 {
		cmd := exec.Command("sh", "-c", "trap '' TERM; echo ready; sleep 60")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		ready, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid
		identity := ProcessIdentity(pid)
		t.Cleanup(func() {
			if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		})
		if _, err := ready.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		orphans, ended = append(orphans, Orphan{PID: pid, Identity: identity}), append(ended, exited)
	}
	started := time.Now()
	if failed, err := ReapOrphans(orphans); err != nil || len(failed) != 0 {
		t.Fatal(failed, err)
	}
	if took := time.Since(started); took > 6*time.Second {
		t.Fatalf("four orphans took %s", took)
	}
	for _, exited := range ended {
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatal("orphan survived")
		}
	}
}

// Task intent: a new daemon stops an orphan with what it started, including
// what it starts only once told to stop.
func TestReapOrphansStopsWhatWasStartedDuringTheGrace(t *testing.T) {
	name := filepath.Join(t.TempDir(), "child")
	cmd := exec.Command("sh", "-c", `trap 'trap "" TERM; sleep 60 >/dev/null 2>&1 & echo $! >"$CHILD"' TERM; echo ready; while :; do sleep 0.1; done`)
	cmd.Env = append(os.Environ(), "CHILD="+name)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	identity := ProcessIdentity(pid)
	t.Cleanup(func() {
		if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	failed, reaped := ReapOrphans([]Orphan{{PID: pid, Identity: identity}})
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || child <= 1 {
		t.Fatalf("child PID %q: %v", raw, err)
	}
	// Left alive it expires by itself: nothing here could still show it is ours.
	gone(t, child)
	if reaped != nil || len(failed) != 0 {
		t.Fatal(failed, reaped)
	}
}

// Task intent: stopping an orphan also stops what it forks after the last
// listing taken before SIGKILL.
func TestReapOrphansStopsWhatWasForkedAfterTheFinalListing(t *testing.T) {
	name := filepath.Join(t.TempDir(), "child")
	cmd := exec.Command("sh", "-c", `trap '' TERM; echo ready; read go; sleep 60 >/dev/null 2>&1 & echo $! >"$CHILD"; wait`)
	cmd.Env = append(os.Environ(), "CHILD="+name)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	identity := ProcessIdentity(pid)
	t.Cleanup(func() {
		if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()

	child, childIdentity := 0, ""
	t.Cleanup(func() {
		if child > 1 && childIdentity != "" && ProcessIdentity(child) == childIdentity {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})
	calls := 0
	// The second listing is the last before SIGKILL: fork once it has been read.
	listing = func() ([]procInfo, error) {
		calls++
		if calls != 2 {
			return listProcesses()
		}
		before, err := listProcesses()
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(stdin, "\n"); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); child == 0; time.Sleep(20 * time.Millisecond) {
			if b, err := os.ReadFile(name); err == nil && strings.HasSuffix(string(b), "\n") {
				child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
			if child == 0 && time.Now().After(deadline) {
				t.Fatal("the child was not named")
			}
		}
		childIdentity = ProcessIdentity(child)
		return before, nil
	}
	t.Cleanup(func() { listing = listProcesses })

	failed, reaped := ReapOrphans([]Orphan{{PID: pid, Identity: identity}})
	if child <= 1 {
		t.Fatal("nothing was forked after the listing")
	}
	if reaped != nil || len(failed) != 0 {
		t.Fatal(failed, reaped)
	}
	gone(t, child)
}

// Task intent: a group is signalled only while something shown to be the one
// started is in it, so a reused group number is left alone.
func TestJobLeavesAGroupItCannotShowIsItsOwn(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	identity := ProcessIdentity(pid)
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })

	job := &WorktreeJob{}
	job.addPGID(pid, nearMiss(t, identity))
	if err := job.Terminate(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("a group led by another process was signalled")
	case <-time.After(200 * time.Millisecond):
	}
}

// Task intent: stopping a service also stops what its ended shell left behind.
func TestJobStopsWhatAnEndedServiceShellLeft(t *testing.T) {
	job := &WorktreeJob{}
	mp, pid := startWorker(t, job, "", "")
	identity := ProcessIdentity(pid)
	<-mp.Done()
	if err := job.Terminate(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ProcessIdentity(pid) == identity; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d survived", pid)
		}
	}
}
