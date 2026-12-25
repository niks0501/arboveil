//go:build windows

package supervisor

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
)

// lockedEnv makes a copy of this test binary shut others out of itself, for
// that long, or for good when it is zero.
const lockedEnv = "ARBOVEIL_TEST_LOCKED"

func init() {
	hold, ok := os.LookupEnv(lockedEnv)
	if !ok {
		return
	}
	access := func(sddl string) {
		sd, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			os.Exit(2)
		}
		acl, _, err := sd.DACL()
		if err != nil || windows.SetSecurityInfo(windows.CurrentProcess(), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil) != nil {
			os.Exit(2)
		}
	}
	access("D:")
	_, _ = os.Stdout.WriteString("locked\n")
	if d, err := time.ParseDuration(hold); err == nil && d > 0 {
		time.Sleep(d)
		access("D:(A;;GA;;;WD)")
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// The debug privilege opens a process whatever its access list says, and some
// CI accounts run with it on.
func dropDebugPrivilege(t *testing.T) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = token.Close() })
	name, err := windows.UTF16PtrFromString("SeDebugPrivilege")
	if err != nil {
		t.Fatal(err)
	}
	off := windows.Tokenprivileges{PrivilegeCount: 1}
	if err := windows.LookupPrivilegeValue(nil, name, &off.Privileges[0].Luid); err != nil {
		t.Fatal(err)
	}
	// An account without the privilege has nothing to drop or restore.
	var was windows.Tokenprivileges
	var size uint32
	if err := windows.AdjustTokenPrivileges(token, false, &off, uint32(unsafe.Sizeof(was)), &was, &size); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.AdjustTokenPrivileges(token, false, &was, 0, nil, nil) })
}

// Task intent: a member that cannot be inspected may be a daemon, so the job is
// not ended atomically over it; it is retried, and reported if it stays so.
func TestStopReportsAMemberItCannotInspect(t *testing.T) {
	dropDebugPrivilege(t)
	for _, tc := range []struct {
		name, hold string
		recovers   bool
	}{{"recovers", "300ms", true}, {"persists", "0s", false}} {
		t.Run(tc.name, func(t *testing.T) {
			job, err := newWorktreeJob()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = job.Terminate() })
			locked := exec.Command(os.Args[0])
			locked.Env = append(os.Environ(), lockedEnv+"="+tc.hold)
			out, err := locked.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := locked.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			t.Cleanup(func() { _ = locked.Process.Kill(); <-ended })
			// The handle from the start still has full access.
			var assigned error
			if err := locked.Process.WithHandle(func(h uintptr) {
				assigned = windows.AssignProcessToJobObject(job.handle, windows.Handle(h))
			}); err != nil || assigned != nil {
				close(ended)
				t.Fatal(err, assigned)
			}
			line, err := bufio.NewReader(out).ReadString('\n')
			go func() { _ = locked.Wait(); close(ended) }()
			if err != nil || line != "locked\n" {
				t.Fatalf("%q: %v", line, err)
			}

			spared, err := stopAllButDaemons(job, 0)
			if !spared {
				t.Fatal("the job was left to be ended with an uninspected member")
			}
			if tc.recovers {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "open process") {
				t.Fatalf("error %v, want the member that could not be opened", err)
			}
			select {
			case <-ended:
				if !tc.recovers {
					t.Fatal("a member that could not be inspected was stopped")
				}
			case <-time.After(2 * time.Second):
				if tc.recovers {
					t.Fatal("the member survived once it could be inspected")
				}
			}
		})
	}
}

// Task intent: a job that cannot be listed may hold a daemon, so cancelling
// does not end what is in it atomically, and is reported incomplete.
func TestStopSparesAJobItCannotList(t *testing.T) {
	job, err := newWorktreeJob()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = job.Terminate() })
	member := exec.Command("ping", "-n", "60", "127.0.0.1")
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	t.Cleanup(func() { _ = member.Process.Kill(); <-ended })
	var assigned error
	err = member.Process.WithHandle(func(h uintptr) {
		assigned = windows.AssignProcessToJobObject(job.handle, windows.Handle(h))
	})
	go func() { _ = member.Wait(); close(ended) }()
	if err != nil || assigned != nil {
		t.Fatal(err, assigned)
	}
	unlisted := errors.New("the job cannot be listed")
	listJob = func(windows.Handle) ([]uint32, error) { return nil, unlisted }
	t.Cleanup(func() { listJob = jobPIDs })
	if err := (&Tree{job: job}).Kill(); !errors.Is(err, unlisted) {
		t.Fatalf("got %v", err)
	}
	select {
	case <-ended:
		t.Fatal("a member of a job that could not be listed was stopped")
	case <-time.After(time.Second):
	}
}

// Task intent: a standby migration that fails to launch leaves no job handle
// open in the daemon.
func TestRunBackgroundClosesTheJobOfAFailedLaunch(t *testing.T) {
	count := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")
	handles := func() int {
		var n uint32
		if ok, _, err := count.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n))); ok == 0 {
			t.Fatal(err)
		}
		return int(n)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	launch := func() {
		if err := RunBackground(t.Context(), "exit 0", missing, os.Environ()); err == nil {
			t.Fatal("launched in a missing directory")
		}
	}
	launch()
	before := handles()
	for range 200 {
		launch()
	}
	if grew := handles() - before; grew >= 100 {
		t.Fatalf("200 failed launches left %d handles open", grew)
	}
}

// Task intent: a startup rollback that cannot stop a service is a safety stop,
// not a service that was only not ready.
func TestManagerReportsARollbackItCannotDo(t *testing.T) {
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(event) })
	manager := NewManager(nil)
	dir := t.TempDir()
	failed := make(chan error, 1)
	go func() {
		_, err := manager.StartWorktree(t.Context(), StartOptions{
			WorktreeKey:  "worktree",
			WorktreePath: dir,
			Config:       &config.Config{Services: map[string]config.ServiceConfig{"web": {Cmd: "ping -n 60 127.0.0.1", Ready: "regex:never printed"}}},
			Timeout:      3 * time.Second,
		})
		failed <- err
	}()
	var job *WorktreeJob
	for deadline := time.Now().Add(2 * time.Second); job == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the service never started")
		}
		manager.mu.Lock()
		if grp := manager.groups["worktree"]; grp != nil && len(grp.services) > 0 {
			job, grp.job = grp.job, &WorktreeJob{handle: event}
		}
		manager.mu.Unlock()
	}
	t.Cleanup(func() { _ = job.Terminate() })
	err = <-failed
	if a := aperr.From(err); err == nil || a.Code != "SERVICE_STOP_FAILED" || aperr.Classify(a.Code).FallbackSafe || !strings.Contains(a.Reason, "readiness probe") {
		t.Fatalf("got %v", err)
	}
}

// Task intent: a service that cannot be stopped is a safety stop for whatever
// asked for the stop.
func TestManagerReportsAServiceItCannotStop(t *testing.T) {
	// A handle that is no job, which no termination accepts.
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(event) })
	manager := NewManager(nil)
	manager.groups["worktree"] = &worktreeGroup{job: &WorktreeJob{handle: event}}
	stopped := manager.StopWorktree("worktree")
	if a := aperr.From(stopped); stopped == nil || a.Code != "SERVICE_STOP_FAILED" || aperr.Classify(a.Code).FallbackSafe {
		t.Fatalf("got %v", stopped)
	}
}
