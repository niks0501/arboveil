package cli_test

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// openTerminal returns both ends of a new pseudo-terminal.
func openTerminal(t *testing.T) (master, terminal *os.File) {
	t.Helper()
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
	terminal, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = terminal.Close() })
	return master, terminal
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
