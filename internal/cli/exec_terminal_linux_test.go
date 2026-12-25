package cli_test

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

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

// Task intent: exec adopts what its command orphans, and a long session does
// not pile up those that ended.
func TestExecReapsAdoptedProcesses(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	// The sleeper's parent ends at once. $PPID is exec.
	script := `(sleep 2 >/dev/null & echo $! >pid); read pid <pid; sleep 1
awk -v parent=$PPID '{ print ($4 == parent ? "adopted" : "not adopted") }' /proc/$pid/stat; sleep 2
test -e /proc/$pid && echo unreaped || echo reaped`
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--", "sh", "-c", script)
	if code != 0 || strings.Join(strings.Fields(out), " ") != "adopted reaped" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
}
