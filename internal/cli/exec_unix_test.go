//go:build !windows

package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Task intent: exec forwards SIGTERM to the whole tree and exits as a shell
// would, and a harness that SIGKILLs exec's process group leaves nothing behind.
func TestExecSignalsReachGrandchildren(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	for _, tc := range []struct {
		name   string
		mode   string
		signal syscall.Signal
		exit   int
	}{
		{"sigterm", "", syscall.SIGTERM, 143},
		{"sigint", "", syscall.SIGINT, 130},
		// Only a forwarded SIGINT leaves the command's record; the later stop
		// sends SIGTERM.
		{"sigint forwarded", "catch", syscall.SIGINT, 0},
		{"first signal ignored", "stubborn", syscall.SIGINT, 130},
		{"detached", "detached", syscall.SIGTERM, 143},
		{"group killed", "", syscall.SIGKILL, -1},
		{"group killed, detached", "detached", syscall.SIGKILL, -1},
		{"group killed, cleared", "cleared", syscall.SIGKILL, -1},
		{"cleared", "cleared", syscall.SIGTERM, 143},
		{"orphaned, cleared", "orphaned", syscall.SIGTERM, 143},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// macOS gives an orphan to launchd, a documented limit.
			if tc.mode == "orphaned" && runtime.GOOS != "linux" {
				t.Skip("only Linux adopts an orphan")
			}
			pidFile := filepath.Join(t.TempDir(), "grand.pid")
			cmd := exec.Command(bin, "--cwd", worktree, "--home", home, "exec", "--", "node", "tree.js", pidFile, tc.mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			grand := readPID(t, pidFile)
			target := cmd.Process.Pid
			if target <= 1 {
				t.Fatalf("exec PID %d", target)
			}
			if tc.signal == syscall.SIGKILL {
				target = -target
			}
			if err := syscall.Kill(target, tc.signal); err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			code, err := 0, cmd.Wait()
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
			if code != tc.exit {
				t.Fatalf("exec ended with %v, want exit %d", err, tc.exit)
			}
			if tc.mode == "catch" {
				if _, err := os.Stat(pidFile + ".sigint"); err != nil {
					t.Fatalf("the command never got the SIGINT: %v", err)
				}
			}
			waitGone(t, grand)
		})
	}
}

// Task intent: a timeout stops what an ended command left holding its output,
// even a program that cleared its environment.
func TestExecTimeoutStopsWhatAnEndedCommandLeft(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	pidFile := filepath.Join(t.TempDir(), "left.pid")
	left := awaitPID(t, pidFile)
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "5s", "--", "sh", "-c", `env -i /bin/sleep 60 & echo $! >"$0"`, pidFile)
	if code != 124 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	waitGone(t, left())
}

// Task intent: a new daemon stops the services a killed daemon left running.
func TestDaemonStartStopsOrphanedServices(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	mustWriteFile(t, filepath.Join(worktree, "services", "api", "server.js"),
		`require("http").createServer((q, r) => r.end("ok")).listen(+process.env.PORT, "127.0.0.1")`)
	code, out, errOut := runCLI(t, bin, worktree, home, "up", "--json")
	var up struct {
		Services []struct{ PID int }
	}
	if err := json.Unmarshal([]byte(out), &up); code != 0 || err != nil || len(up.Services) != 1 {
		t.Fatalf("up: exit %d, %v\n%s\n%s", code, err, out, errOut)
	}
	orphan := up.Services[0].PID
	// Signalling group 0 or 1 would reach this test run, or everything.
	if pgid, err := syscall.Getpgid(orphan); orphan <= 1 || err != nil || pgid != orphan {
		t.Fatalf("service PID %d does not lead a group of its own: %d, %v", orphan, pgid, err)
	}
	identity := supervisor.ProcessIdentity(orphan)
	t.Cleanup(func() {
		if identity != "" && supervisor.ProcessIdentity(orphan) == identity {
			_ = syscall.Kill(-orphan, syscall.SIGKILL)
		}
	})
	meta, err := daemon.ReadMeta(home)
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(meta.PID)
	if err == nil {
		err = proc.Kill()
	}
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, meta.PID)
	if err := syscall.Kill(orphan, 0); err != nil {
		t.Fatalf("service ended with its daemon, so this proves nothing: %v", err)
	}

	if code, out, errOut := runCLI(t, bin, worktree, home, "hydrate", "--json"); code != 0 {
		t.Fatalf("hydrate: %s\n%s", out, errOut)
	}
	waitGone(t, orphan)
}
