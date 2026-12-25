//go:build !windows

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// inOwnProcess runs the calling test again alone in a process of its own, and
// reports whether this is that process. On Linux, starting a tree makes its
// process adopt every orphan from then on, which would leave zombies to the
// tests after it.
func inOwnProcess(t *testing.T) bool {
	t.Helper()
	const own = "ARBOVEIL_TEST_OWN_PROCESS"
	if os.Getenv(own) == t.Name() {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), own+"="+t.Name())
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("%v\n%s", err, out)
	}
	return false
}

// Task intent: a signal that arrives while exec waits for the daemon stops the
// command from starting.
func TestRunTreeStartsNothingAfterASignal(t *testing.T) {
	if !inOwnProcess(t) {
		return
	}
	ran := filepath.Join(t.TempDir(), "ran")
	abandoned := make(chan struct{})
	// A daemon that answers only once it is given up, or too late.
	guard := func(supervisor.Owned) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			return err
		}
		select {
		case <-abandoned:
			return errors.New("abandoned")
		case <-time.After(5 * time.Second):
			return nil
		}
	}
	res, err := runTree(exec.Command("touch", ran), 0, guard, func() { close(abandoned) })
	if err != nil || !res.unstarted || res.code != 128+int(syscall.SIGTERM) {
		t.Fatalf("got %+v, %v", res, err)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}

// Task intent: cancelling exec as the command ends still stops what the command
// left running.
func TestRunTreeStopsAWorkerWhenASignalRacesTheExit(t *testing.T) {
	if !inOwnProcess(t) {
		return
	}
	dir := t.TempDir()
	name, named := filepath.Join(dir, "worker"), filepath.Join(dir, "named")
	cmd := exec.Command("sh", "-c", `trap '' TERM; sleep 30 >/dev/null 2>&1 & echo $! >"$WORKER"; while [ ! -e "$NAMED" ]; do sleep 0.02; done; kill -TERM $PPID`)
	cmd.Env = append(os.Environ(), "WORKER="+name, "NAMED="+named)
	// The worker is told apart while it surely runs: once runTree returns its
	// number may be another process's. It ends by itself should the test fail.
	var pid int
	var identity string
	owned := make(chan struct{})
	go func() {
		defer close(owned)
		for deadline := time.Now().Add(5 * time.Second); identity == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if b, err := os.ReadFile(name); err == nil && strings.HasSuffix(string(b), "\n") {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				identity = supervisor.ProcessIdentity(pid)
			}
		}
		_ = os.WriteFile(named, nil, 0o600)
	}()
	res, err := runTree(cmd, 0, func(supervisor.Owned) error { return nil }, func() {})
	<-owned
	if pid <= 1 || identity == "" {
		t.Fatalf("the worker was not named: %d", pid)
	}
	if err != nil || !res.interrupted {
		t.Fatalf("got %+v, %v", res, err)
	}
	// An ended worker nobody has waited for yet has no identity either.
	for deadline := time.Now().Add(5 * time.Second); supervisor.ProcessIdentity(pid) == identity; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d survived", pid)
		}
	}
}
