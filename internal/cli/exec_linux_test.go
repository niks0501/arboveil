package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Task intent: a command under --timeout can still prompt at the terminal
// instead of being stopped for reading it from a background group.
func TestExecTimeoutKeepsTerminalPrompts(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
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
	defer terminal.Close()

	cmd := exec.Command(bin, "--cwd", worktree, "--home", home, "exec", "--timeout", "20s", "--", "sh", "-c", "read answer </dev/tty && echo got-$answer")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = terminal, terminal, terminal
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	seen := make(chan struct{})
	go func() {
		var out strings.Builder
		buf := make([]byte, 1024)
		for {
			k, err := master.Read(buf)
			out.Write(buf[:k])
			if strings.Contains(out.String(), "got-yes") {
				close(seen)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	if _, err := master.WriteString("yes\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-seen:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the command never read the terminal")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
