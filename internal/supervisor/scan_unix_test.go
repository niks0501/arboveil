//go:build !windows

package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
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
	for deadline := time.Now().Add(5 * time.Second); ProcessIdentity(pid) != ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the worker survived the second stop")
		}
	}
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
	// A listing taken as the shell ended, before its group was recorded.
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

// Task intent: cancelling a standby migration returns even when its tree cannot
// be stopped, and says so.
func TestRunBackgroundCancelsWithoutAListing(t *testing.T) {
	failListing(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	returned := make(chan error, 1)
	dir := t.TempDir()
	go func() { returned <- RunBackground(ctx, "exec sleep 40", dir, os.Environ()) }()
	select {
	case err := <-returned:
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "may still be running") {
			t.Fatalf("got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancelling waited for the migration to end by itself")
	}
}
