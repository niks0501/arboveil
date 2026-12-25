//go:build windows

package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The command exec runs in TestExecCtrlCStopsGrandchildren. Its grandchild leads
// a new process group, which Ctrl+C does not reach.
func TestCtrlCHelper(t *testing.T) {
	pidFile := os.Getenv("ARBOVEIL_CTRLC_PID")
	switch os.Getenv("ARBOVEIL_CTRLC_ROLE") {
	case "grandchild":
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0600)
		time.Sleep(time.Minute)
	case "child":
		grandchild := exec.Command(os.Args[0], "-test.run=^TestCtrlCHelper$")
		grandchild.Env = append(os.Environ(), "ARBOVEIL_CTRLC_ROLE=grandchild")
		grandchild.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
		if err := grandchild.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
				break
			}
		}
		if os.Getenv("ARBOVEIL_CTRLC_HANDLE") == "1" {
			signal.Notify(make(chan os.Signal, 1), os.Interrupt)
			defer os.Exit(0)
		}
		if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_C_EVENT, 0); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("ARBOVEIL_CTRLC_HANDLE") == "1" {
			time.Sleep(time.Second)
			return
		}
		time.Sleep(time.Minute)
	}
}

// Task intent: cancelling exec with Ctrl+C at a console leaves no grandchild.
func TestExecCtrlCStopsGrandchildren(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	// Start the daemon from here, outside the console that gets Ctrl+C.
	if code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", "0"); code != 0 {
		t.Fatalf("hydrate: exit %d\n%s\n%s", code, out, errOut)
	}
	// A runner started in its own process group passes "ignore Ctrl+C" down.
	setHandler := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")
	if ok, _, err := setHandler.Call(0, 0); ok == 0 {
		t.Fatal(err)
	}

	// The command either dies of Ctrl+C or handles it and exits cleanly.
	for _, handles := range []string{"0", "1"} {
		pidFile := filepath.Join(t.TempDir(), "ctrlc.pid")
		// cmd gives exec a real console as stdin, as a terminal would.
		line := fmt.Sprintf(`cmd.exe /s /c ""%s" --cwd "%s" --home "%s" exec -- "%s" -test.run=TestCtrlCHelper <CON >NUL 2>&1"`, bin, worktree, home, os.Args[0])
		cmd := exec.Command("cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line, CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
		cmd.Env = append(os.Environ(), "ARBOVEIL_CTRLC_ROLE=child", "ARBOVEIL_CTRLC_PID="+pidFile, "ARBOVEIL_CTRLC_HANDLE="+handles)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := readPID(t, pidFile)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("exec did not return after Ctrl+C")
		}
		waitGone(t, pid)
	}
}
