//go:build windows

package daemon

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/niks0501/arboveil/internal/supervisor"
	"golang.org/x/sys/windows"
)

func startDetachedDaemon(exePath, homeDir string, proxyPort int) error {
	// Windows holds the process working directory open. Resolve --home before
	// moving the daemon there so a relative override still names the same state.
	home, err := filepath.Abs(homeDir)
	if err != nil {
		return err
	}
	start := func(flags uint32) error {
		cmd := exec.Command(exePath, daemonArgs(home, proxyPort)...)
		cmd.Dir = home
		cmd.Env = append(cmd.Environ(), supervisor.DetachedEnv+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
		return cmd.Start()
	}
	// The daemon needs a console of its own, without a window, for git and every
	// other child to inherit. Under DETACHED_PROCESS, which voids
	// CREATE_NO_WINDOW, each child gets a new console and some end with 0xc000013a.
	baseFlags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	// Escape a harness's kill-on-close Job Object when it permits breakaway.
	err = start(baseFlags | windows.CREATE_BREAKAWAY_FROM_JOB)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, syscall.EACCES) {
		return start(baseFlags)
	}
	return err
}
