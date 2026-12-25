package supervisor

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Task intent: cancelling after an upgrade still spares the daemon the replaced
// program started, and one the program now installed started.
func TestOwnImagesSurviveAnUpgrade(t *testing.T) {
	switch os.Getenv("ARBOVEIL_TEST_UPGRADE") {
	case "daemon":
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	case "replaced":
		spawn := func(program string) int {
			cmd := exec.Command(program, "-test.run=^TestOwnImagesSurviveAnUpgrade$")
			// A mark inherited from an outer exec would keep any process from
			// counting as a daemon.
			env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, MarkPrefix) })
			cmd.Env = append(env, "ARBOVEIL_TEST_UPGRADE=daemon", DetachedEnv+"=1")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
			return cmd.Process.Pid
		}
		path, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		before := spawn(path)
		copyProgram(t, path, path+".new")
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		after := spawn(path)
		images, err := ownImages()
		if err != nil {
			t.Fatal(err)
		}
		if !independent(before, images) || !independent(after, images) {
			t.Fatalf("spared: the replaced program's daemon %v, the installed one's %v", independent(before, images), independent(after, images))
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "program")
	copyProgram(t, self, program)
	cmd := exec.Command(program, "-test.run=^TestOwnImagesSurviveAnUpgrade$")
	cmd.Env = append(os.Environ(), "ARBOVEIL_TEST_UPGRADE=replaced")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func copyProgram(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o700); err != nil {
		t.Fatal(err)
	}
}

// Task intent: a group that answers with a refusal, and that no listing shows,
// is reported as still running, not counted as stopped.
func TestJobReportsAGroupItMayNotSee(t *testing.T) {
	job := &WorktreeJob{}
	mp, _ := startWorker(t, job, "", "")
	<-mp.Done()
	restore := func() {
		listing = listProcesses
		probing = func(group int) error { return syscall.Kill(-group, 0) }
	}
	t.Cleanup(restore)
	listing = func() ([]procInfo, error) { return nil, nil }
	probing = func(int) error { return syscall.EPERM }
	first, second := job.Terminate(), job.Terminate()
	restore()
	if first == nil || second == nil {
		t.Fatalf("reported stopped: %v, %v", first, second)
	}
}
