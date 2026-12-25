//go:build linux || darwin

package cli_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// session says how exec stands at its terminal: alone with all three streams on
// it, with a stream taken elsewhere, or as a job of a shell.
type session int

const (
	ownTerminal session = iota
	pipedOutput
	redirectedInput
	shellJob
	shellPipeline
	scriptBackground
	shellResumesBehind
)

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

// atTerminal runs exec as the foreground program of a new pseudo-terminal and
// returns the terminal's other end with what the session has printed.
func atTerminal(t *testing.T, how session, args ...string) (*exec.Cmd, *os.File, func(want string)) {
	t.Helper()
	bin, _, worktree, home := execRepo(t)
	master, terminal := openTerminal(t)

	var mu sync.Mutex
	var out strings.Builder
	record := writer(func(p []byte) {
		mu.Lock()
		defer mu.Unlock()
		out.Write(p)
	})
	run := append([]string{bin, "--cwd", worktree, "--home", home, "exec"}, args...)
	// Interactive, as a person's shell is: the old bash of macOS does not notice
	// a stopped job in a script.
	person := []string{"bash", "--norc", "--noprofile", "-i", "-c"}
	if how == shellJob {
		run = append(append(person, `"$0" "$@"; echo suspended; fg; echo "ended $?"`), run...)
	}
	switch how {
	case shellPipeline:
		// The other program of the job asks at the terminal once the command runs.
		run = append([]string{"bash", "-c", `set -m; "$0" "$@" | sh -c 'trap "" INT; read line; echo "got-$line"; read answer </dev/tty; echo peer-$answer'; echo ended-${PIPESTATUS[0]}`}, run...)
	case shellResumesBehind:
		run = append(append(person, `"$0" "$@"; echo suspended; bg; wait; read answer; echo shell-$answer`), run...)
	case scriptBackground:
		run = append([]string{"bash", "-c", `"$0" "$@" & wait $!`}, run...)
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
		// Which process is stopped or holds the terminal is what a failure turns on.
		table, err := exec.Command("ps", "-ww", "-A", "-o", "pid=,ppid=,pgid=,tpgid=,stat=,command=").Output()
		var ours []string
		for _, line := range strings.Split(string(table), "\n") {
			if strings.Contains(line, worktree) || strings.Contains(line, "echo ready") {
				ours = append(ours, line)
			}
		}
		t.Fatalf("never saw %q in %q; pid ppid pgid tpgid stat command (%v):\n%s", want, out.String(), err, strings.Join(ours, "\n"))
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
			// What the command starts after catching Ctrl+C is left running.
			pidFile := filepath.Join(t.TempDir(), "worker.pid")
			worker := awaitPID(t, pidFile)
			cmd, master, see := atTerminal(t, how, "--", "sh", "-c", `trap 'echo caught' INT; echo ready; until read answer </dev/tty; do :; done; sleep 30 </dev/null >/dev/null 2>&1 & echo $! >"$0"; echo got-$answer`, pidFile)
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
			if !supervisor.IsPIDAlive(worker()) {
				t.Fatal("a normal exit stopped what the command left running")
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

// Task intent: a program down a pipe, as a pager, can still read the terminal.
// Ctrl+C typed meanwhile is the command's to handle, and a SIGINT sent to exec
// cannot then be told from it.
func TestExecLendsTheTerminalDownAPipeline(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "exec.pid")
	cmd, master, see := atTerminal(t, shellPipeline, "--", "sh", "-c", `echo $PPID >"$0"; n=0; trap 'n=$((n+1)); echo caught-$n >/dev/tty' INT; echo ready; while [ $n -lt 2 ]; do sleep 1; done; sleep 3; echo finished >/dev/tty`, pidFile)
	see("got-ready")
	// Nothing printed shows the peer has reached its read.
	time.Sleep(time.Second)
	typed(t, master, "\x03")
	see("caught-1")
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("exec PID %q: %v", raw, err)
	}
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	see("caught-2")
	typed(t, master, "yes\n")
	see("peer-yes")
	// Past the grace a cancelled command is given.
	see("finished")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: once the pager has exited, a SIGINT sent to exec stops the tree
// again.
func TestExecInterruptStopsTheTreeOnceThePagerExits(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "exec.pid")
	cmd, master, see := atTerminal(t, shellPipeline, "--", "sh", "-c", `echo $PPID >"$0"; trap 'echo caught >/dev/tty' INT; echo ready; while :; do sleep 1; done`, pidFile)
	see("got-ready")
	// Nothing printed shows the peer has reached its read.
	time.Sleep(time.Second)
	typed(t, master, "yes\n")
	see("peer-yes")
	// The shell has yet to reap it.
	time.Sleep(time.Second)
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("exec PID %q: %v", raw, err)
	}
	// The first is passed on and hands the terminal back.
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	see("caught")
	time.Sleep(time.Second)
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	see("ended-130")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: after Ctrl+Z and bg, exec leaves the shell its terminal.
func TestExecResumedBehindLeavesTheShellItsTerminal(t *testing.T) {
	cmd, master, see := atTerminal(t, shellResumesBehind, "--", "sh", "-c", "echo ready; sleep 3")
	see("ready")
	typed(t, master, "\x1a")
	see("suspended")
	typed(t, master, "yes\n")
	see("shell-yes")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Task intent: exec in the background of a script leaves the script its
// terminal, and so its Ctrl+C.
func TestExecInAScriptsBackgroundTakesNoTerminal(t *testing.T) {
	cmd, _, see := atTerminal(t, scriptBackground, "--", "sh", "-c", `test "$(ps -o tpgid= -p $$ | tr -d ' ')" = "$(ps -o pgid= -p $$ | tr -d ' ')" && echo holds-it || echo left-it`)
	see("left-it")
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
