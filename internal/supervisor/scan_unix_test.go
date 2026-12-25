//go:build !windows

package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
)

// failListing makes the process listing fail after its first ok calls, until
// the returned switch is turned off.
func failListing(t *testing.T, ok int32) *atomic.Bool {
	t.Helper()
	var broken atomic.Bool
	var calls atomic.Int32
	broken.Store(true)
	listing = func() ([]procInfo, error) {
		if broken.Load() && calls.Add(1) > ok {
			return nil, errors.New("the processes cannot be listed")
		}
		return listProcesses()
	}
	t.Cleanup(func() { listing = listProcesses })
	return &broken
}

// startWorker runs a service shell that starts a worker and then does then. The
// worker is named in a file: the shell's pipes close as soon as it is waited for.
func startWorker(t *testing.T, job *WorktreeJob, first, then string) (*managedProcess, int) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "worker")
	mp, err := startManagedProcess(job, first+"sleep 60 >/dev/null 2>&1 & echo $! >\"$WORKER\"; "+then, t.TempDir(), append(os.Environ(), "WORKER="+name))
	if err != nil {
		t.Fatal(err)
	}
	pid := 0
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(name); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if pid == 0 && time.Now().After(deadline) {
			t.Fatal("the worker was not named")
		}
	}
	identity := ProcessIdentity(pid)
	t.Cleanup(func() {
		if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = job.Terminate()
		<-mp.Done()
	})
	return mp, pid
}

// Task intent: a listing that fails is not taken for an empty group, so a later
// stop still reaches the service.
func TestJobKeepsAGroupItCouldNotList(t *testing.T) {
	job := &WorktreeJob{}
	// The worker inherits the ignored SIGTERM, and outlives its shell.
	mp, pid := startWorker(t, job, "trap '' TERM; ", "")
	<-mp.Done()
	broken := failListing(t, 1)
	if err := job.Terminate(); err == nil {
		t.Fatal("a stop that could not list processes reported success")
	}
	broken.Store(false)
	if err := job.Terminate(); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
}

// Task intent: a stop does not report success for what an ended shell left when
// it could not be listed.
func TestJobReportsWhatAnUnlistedShellLeft(t *testing.T) {
	broken := failListing(t, 0)
	job := &WorktreeJob{}
	mp, _ := startWorker(t, job, "", "")
	<-mp.Done()
	broken.Store(false)
	if err := job.Terminate(); err == nil {
		t.Fatal("reported stopped while the worker runs")
	}
}

// Task intent: a stop running as a service shell ends does not give up its
// group before what the shell left is recorded.
func TestJobKeepsAGroupWhoseShellIsNotReaped(t *testing.T) {
	job := &WorktreeJob{}
	mp, _ := startWorker(t, job, "", "wait")
	// Listings taken as the shell ended, before its group was recorded.
	listing = func() ([]procInfo, error) { return nil, nil }
	t.Cleanup(func() { listing = listProcesses })
	if _, err := job.signalGroup(nil, mp.pid, 0); err != nil {
		t.Fatal(err)
	}
	all, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	if sent, err := job.signalGroup(all, mp.pid, 0); !sent || err != nil {
		t.Fatalf("the running group was given up: %v, %v", sent, err)
	}
}

// Task intent: a shell that forks and ends after it was listed does not hide
// what it left, while its exit is yet to be recorded.
func TestJobStopsWhatAListedShellLeftAsItEnded(t *testing.T) {
	name := filepath.Join(t.TempDir(), "child")
	cmd := exec.Command("sh", "-c", `read go; sleep 30 >/dev/null 2>&1 & echo $! >"$CHILD"`)
	cmd.Env = append(os.Environ(), "CHILD="+name)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	shell := cmd.Process.Pid
	job := &WorktreeJob{}
	job.addPGID(shell, ProcessIdentity(shell))
	job.groups[shell].unreaped = true
	listed, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, "\n"); err != nil {
		t.Fatal(err)
	}
	awaitExit(shell)
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 1 {
		t.Fatalf("child %q", b)
	}
	if sent, err := job.signalGroup(listed, shell, syscall.SIGKILL); !sent || err != nil {
		t.Fatalf("signalled %v, %v", sent, err)
	}
	gone(t, pid)
}

// Task intent: a process forked while a listing was read, and so left out of
// it, is still stopped.
func TestJobStopsWhatAStaleListingMissed(t *testing.T) {
	job := &WorktreeJob{}
	mp, pid := startWorker(t, job, "", "")
	<-mp.Done()
	stale := true
	listing = func() ([]procInfo, error) {
		if stale {
			stale = false
			return nil, nil
		}
		return listProcesses()
	}
	t.Cleanup(func() { listing = listProcesses })
	if err := job.Terminate(); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
}

// Task intent: a live group whose members cannot be shown to be its command's is
// reported, neither counted as stopped nor signalled.
func TestJobReportsASuccessorItCannotShowIsItsOwn(t *testing.T) {
	dir := t.TempDir()
	script, ready, next := filepath.Join(dir, "worker.sh"), filepath.Join(dir, "ready"), filepath.Join(dir, "next")
	if err := os.WriteFile(script, []byte(`trap 'sleep 60 & echo $! >"$NEXT"; exit 0' TERM; : >"$READY"; while :; do sleep 0.02; done`), 0o600); err != nil {
		t.Fatal(err)
	}
	job := &WorktreeJob{}
	mp, err := startManagedProcess(job, `sh "$SCRIPT" >/dev/null 2>&1 & while [ ! -e "$READY" ]; do sleep 0.02; done`, dir, append(os.Environ(), "SCRIPT="+script, "READY="+ready, "NEXT="+next))
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	var identity string
	t.Cleanup(func() {
		if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = job.Terminate()
	})
	<-mp.Done()
	first := job.Terminate()
	b, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	identity = ProcessIdentity(pid)
	if identity == "" {
		t.Fatalf("the successor %d was signalled", pid)
	}
	if first == nil || job.Terminate() == nil {
		t.Fatalf("reported stopped while process %d runs", pid)
	}
	if ProcessIdentity(pid) != identity {
		t.Fatalf("the successor %d was signalled", pid)
	}
}

// Task intent: an orphaned group that outlived its leader is kept and reported,
// and nothing in it is signalled.
func TestReapOrphansKeepsALeaderlessGroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 60 >/dev/null 2>&1 & echo $!; read go")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader := Orphan{PID: cmd.Process.Pid, Identity: ProcessIdentity(cmd.Process.Pid)}
	var pid int
	if _, err := fmt.Fscan(stdout, &pid); err != nil || pid <= 1 {
		t.Fatalf("worker %d: %v", pid, err)
	}
	identity := ProcessIdentity(pid)
	t.Cleanup(func() {
		if identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	_ = stdin.Close()
	_ = cmd.Wait()

	failed, err := ReapOrphans([]Orphan{leader})
	if err == nil || !slices.Equal(failed, []Orphan{leader}) {
		t.Fatalf("forgot a group still running: %v, %v", failed, err)
	}
	if ProcessIdentity(pid) != identity {
		t.Fatalf("signalled the worker %d", pid)
	}
}

// Task intent: a command still running is stopped though nothing can be listed,
// and the stop says what it could not check.
func TestStopEndsItsOwnGroupWhenNothingCanBeListed(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	m := &members{root: process{pid, ProcessIdentity(pid)}, group: pid, unreaped: true}
	broken := failListing(t, 0)
	exited := make(chan struct{})
	t.Cleanup(func() {
		broken.Store(false)
		_ = cmd.Process.Kill()
		<-exited
	})
	// Not reaped until the stop returns, as the lock it holds would have it.
	go func() {
		awaitExit(pid)
		m.mu.Lock()
		m.leaderEnded()
		m.mu.Unlock()
		_ = cmd.Wait()
		close(exited)
	}()
	if err := m.stop(); err == nil {
		t.Fatal("a stop that could not list processes reported success")
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the command survived")
	}
}

// Task intent: a service whose shell still runs is stopped though nothing can be
// listed, and the failure stops the caller whatever it was doing.
func TestManagerStopsARunningShellItCannotList(t *testing.T) {
	job := &WorktreeJob{}
	mp, pid := startWorker(t, job, "", "wait")
	manager := NewManager(nil)
	manager.groups["worktree"] = &worktreeGroup{job: job}
	broken := failListing(t, 0)
	err := manager.StopWorktree("worktree")
	broken.Store(false)
	if a := aperr.From(err); err == nil || a.Code != "SERVICE_STOP_FAILED" || aperr.Classify(a.Code).FallbackSafe {
		t.Fatalf("got %v", err)
	}
	select {
	case <-mp.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the shell survived")
	}
	gone(t, pid)
}

// Task intent: a group is not given up because what showed it ours ended
// between the listing and the signal.
func TestJobKeepsAGroupWhoseKnownMemberJustEnded(t *testing.T) {
	job := &WorktreeJob{}
	mp, _ := startWorker(t, job, "", "")
	<-mp.Done()
	all, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	reading = func(int) (procInfo, error) { return procInfo{}, os.ErrNotExist }
	t.Cleanup(func() { reading = readProcess })
	if kept, err := job.signalGroup(all, mp.pid, syscall.SIGTERM); !kept || err != nil {
		t.Fatalf("a running group was given up: %v, %v", kept, err)
	}
	if _, err := job.signalGroup(all, mp.pid, syscall.SIGKILL); err == nil {
		t.Fatal("a group that was not signalled was reported stopped")
	}
}

// Task intent: a member of a service that cannot be read is not taken to have
// ended.
func TestJobReportsAMemberItCannotRead(t *testing.T) {
	job := &WorktreeJob{}
	mp, pid := startWorker(t, job, "", "")
	<-mp.Done()
	listing = func() ([]procInfo, error) { return nil, nil }
	reading = func(of int) (procInfo, error) {
		if of == pid {
			return procInfo{}, os.ErrPermission
		}
		return readProcess(of)
	}
	t.Cleanup(func() { listing, reading = listProcesses, readProcess })
	if err := job.Terminate(); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("got %v", err)
	}
	listing, reading = listProcesses, readProcess
	if err := job.Terminate(); err != nil {
		t.Fatal(err)
	}
	gone(t, pid)
}

// Task intent: cancelling a standby migration returns even when its tree cannot
// be listed, ends the shell's own group, and says it may still be running until
// a later stop shows otherwise.
func TestRunBackgroundCancelsWithoutAListing(t *testing.T) {
	broken := failListing(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	dir := t.TempDir()
	name := filepath.Join(dir, "child")
	go func() {
		returned <- RunBackground(ctx, "sleep 40 & echo $! >child; wait", dir, os.Environ())
	}()
	pid := 0
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(name); err == nil && strings.HasSuffix(string(b), "\n") {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if pid == 0 && time.Now().After(deadline) {
			t.Fatal("the child was not named")
		}
	}
	identity := ProcessIdentity(pid)
	t.Cleanup(func() {
		if pid > 1 && identity != "" && ProcessIdentity(pid) == identity {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	cancel()
	select {
	case err := <-returned:
		var running *StillRunning
		if !errors.Is(err, context.Canceled) || !errors.As(err, &running) {
			t.Fatalf("got %v", err)
		}
		gone(t, pid)
		broken.Store(false)
		if err := running.Stop(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancelling waited for the migration to end by itself")
	}
}

func gone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ProcessIdentity(pid) != ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d survived", pid)
		}
	}
}
