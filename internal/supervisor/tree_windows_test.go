//go:build windows

package supervisor

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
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

// Task intent: a member that cannot be inspected may be a daemon, so the job is
// not ended atomically over it; it is retried, and reported if it stays so.
func TestStopReportsAMemberItCannotInspect(t *testing.T) {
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

// Task intent: a job that cannot be listed may hold a daemon, so it is not
// ended atomically, and the stop is reported incomplete.
func TestStopSparesAJobItCannotList(t *testing.T) {
	job, err := newWorktreeJob()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = job.Terminate() })
	unlisted := errors.New("the job cannot be listed")
	listJob = func(windows.Handle) ([]uint32, error) { return nil, unlisted }
	t.Cleanup(func() { listJob = jobPIDs })
	spared, err := stopAllButDaemons(job, 0)
	if !spared || !errors.Is(err, unlisted) {
		t.Fatalf("spared %v, %v", spared, err)
	}
}
