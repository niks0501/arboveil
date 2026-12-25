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

// atTerminal runs exec as the foreground program of a new pseudo-terminal and
// returns the terminal's other end with what the session has printed.
func atTerminal(t *testing.T, args ...string) (*exec.Cmd, *os.File, func(want string)) {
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

	cmd := exec.Command(bin, append([]string{"--cwd", worktree, "--home", home, "exec"}, args...)...)
	cmd.Dir = worktree
	cmd.Stdin, cmd.Stdout, cmd.Stderr = terminal, terminal, terminal
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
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
	var mu sync.Mutex
	var out strings.Builder
	go func() {
		buf := make([]byte, 1024)
		for {
			k, err := master.Read(buf)
			mu.Lock()
			out.Write(buf[:k])
			mu.Unlock()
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
	cmd, master, see := atTerminal(t, "--timeout", "20s", "--", "sh", "-c", "read answer </dev/tty && echo got-$answer")
	typed(t, master, "yes\n")
	see("got-yes")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: Ctrl+C and Ctrl+Z stay with the
// program at the terminal and do not end its session.
func TestExecTerminalKeysStayWithTheCommand(t *testing.T) {
	cmd, master, see := atTerminal(t, "--", "sh", "-c", "trap 'echo caught' INT; echo ready; until read answer; do :; done; echo got-$answer")
	see("ready")
	typed(t, master, "\x03")
	see("caught")
	typed(t, master, "\x1a")
	// Longer than the grace a cancelled command is given.
	time.Sleep(3 * time.Second)
	typed(t, master, "yes\n")
	see("got-yes")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: a SIGINT sent to exec itself reaches
// the command and ends the session even if the command ignores it.
func TestExecDirectInterruptEndsTerminalSession(t *testing.T) {
	cmd, _, see := atTerminal(t, "--", "sh", "-c", "trap 'echo caught' INT; echo ready; while :; do sleep 1; done")
	see("ready")
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	see("caught")
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("exec ended with %v, want exit 130", err)
	}
}
