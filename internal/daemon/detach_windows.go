//go:build windows

package daemon

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func startDetachedDaemon(exePath string, args []string) error {
	baseFlags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS | windows.CREATE_NO_WINDOW)

	// Prefer breaking away from a calling agent harness's kill-on-close Job Object so closing one
	// harness command does not tear down the shared local daemon and sibling worktrees.
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: baseFlags | windows.CREATE_BREAKAWAY_FROM_JOB,
		HideWindow:    true,
	}
	err := cmd.Start()
	if err == nil {
		return nil
	}
	// If the caller's Job Object forbids breakaway (ERROR_ACCESS_DENIED), retry without breakaway.
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, syscall.EACCES) {
		retry := exec.Command(exePath, args...)
		retry.Stdin = nil
		retry.Stdout = nil
		retry.Stderr = nil
		retry.Env = os.Environ()
		retry.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: baseFlags,
			HideWindow:    true,
		}
		return retry.Start()
	}
	return err
}
