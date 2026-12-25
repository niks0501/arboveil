package cli_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// session says how exec stands at its terminal: alone with all three streams on
// it, with a stream taken elsewhere, or as a job of a shell.
type session int

const (
	ownTerminal session = iota
	pipedOutput
	redirectedInput
	shellJob
)

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

// atTerminal runs exec as the foreground program of a new pseudo-terminal and
// returns the terminal's other end with what the session has printed.
func atTerminal(t *testing.T, how session, args ...string) (*exec.Cmd, *os.File, func(want string)) {
	t.Helper()
	bin, _, worktree, home := execRepo(t)
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = terminal.Close() })

	var mu sync.Mutex
	var out strings.Builder
	record := writer(func(p []byte) {
		mu.Lock()
		defer mu.Unlock()
		out.Write(p)
	})
	run := append([]string{bin, "--cwd", worktree, "--home", home, "exec"}, args...)
	if how == shellJob {
		run = append([]string{"bash", "-c", `set -m; "$0" "$@"; echo suspended; fg; echo "ended $?"`}, run...)
	}
	cmd := exec.Command(run[0], run[1:]...)
	cmd.Dir = worktree
	cmd.Stdin, cmd.Stdout, cmd.Stderr = terminal, terminal, terminal
	switch how {
	case pipedOutput:
		cmd.Stdout = record
	case redirectedInput:
		null, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = null.Close() })
		cmd.Stdin = null
	}
	// Stderr is the terminal in every session.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 2}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	t.Cleanup(func() {
		if !ended {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	go func() {
		buf := make([]byte, 1024)
		for {
			k, err := master.Read(buf)
			record(buf[:k])
			if err != nil {
				return
			}
		}
	}()
	see := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			mu.Lock()
			found := strings.Contains(out.String(), want)
			mu.Unlock()
			if found {
				return
			}
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("never saw %q in %q", want, out.String())
	}
	t.Cleanup(func() { ended = cmd.ProcessState != nil })
	return cmd, master, see
}

func typed(t *testing.T, master *os.File, keys string) {
	t.Helper()
	if _, err := master.WriteString(keys); err != nil {
		t.Fatal(err)
	}
}

// Task intent: a command under --timeout can still prompt at the terminal
// instead of being stopped for reading it from a background group.
func TestExecTimeoutKeepsTerminalPrompts(t *testing.T) {
	cmd, master, see := atTerminal(t, ownTerminal, "--timeout", "20s", "--", "sh", "-c", "read answer </dev/tty && echo got-$answer")
	typed(t, master, "yes\n")
	see("got-yes")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

var sessions = map[string]session{"terminal": ownTerminal, "piped output": pipedOutput, "redirected input": redirectedInput}

// Task intent: Ctrl+C stays with the program at the terminal and does not end
// its session.
func TestExecTerminalKeysStayWithTheCommand(t *testing.T) {
	for name, how := range sessions {
		t.Run(name, func(t *testing.T) {
			cmd, master, see := atTerminal(t, how, "--", "sh", "-c", "trap 'echo caught' INT; echo ready; until read answer </dev/tty; do :; done; echo got-$answer")
			see("ready")
			typed(t, master, "\x03")
			see("caught")
			// Longer than the grace a cancelled command is given.
			time.Sleep(3 * time.Second)
			typed(t, master, "yes\n")
			see("got-yes")
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Task intent: Ctrl+Z suspends exec with its command, giving the shell its
// terminal back, and resuming it lets the command read again.
func TestExecSuspendsWithItsCommand(t *testing.T) {
	cmd, master, see := atTerminal(t, shellJob, "--", "sh", "-c", "echo ready; read answer; echo got-$answer")
	see("ready")
	typed(t, master, "\x1a")
	see("suspended")
	typed(t, master, "yes\n")
	see("got-yes")
	see("ended 0")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: a SIGINT sent to exec itself reaches the command and ends the
// session even if the command ignores it.
func TestExecDirectInterruptEndsTerminalSession(t *testing.T) {
	for name, how := range sessions {
		t.Run(name, func(t *testing.T) {
			cmd, _, see := atTerminal(t, how, "--", "sh", "-c", "trap 'echo caught' INT; echo ready; while :; do sleep 1; done")
			see("ready")
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			see("caught")
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 130 {
				t.Fatalf("exec ended with %v, want exit 130", err)
			}
		})
	}
}

// Task intent: a long session does not pile up the ended processes that exec
// adopts from its command.
func TestExecReapsAdoptedProcesses(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	script := `for i in 1 2 3; do (sleep 0.1 &); done; sleep 1
for stat in /proc/[0-9]*/stat; do awk -v parent=$PPID '$3 == "Z" && $4 == parent' "$stat" 2>/dev/null; done; echo checked`
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--", "sh", "-c", script)
	if code != 0 || strings.TrimSpace(out) != "checked" {
		t.Fatalf("ended processes left unreaped: exit %d\n%s\n%s", code, out, errOut)
	}
}
