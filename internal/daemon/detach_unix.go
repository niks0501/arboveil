//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"syscall"
)

func startDetachedDaemon(exePath, homeDir string, proxyPort int) error {
	cmd := exec.Command(exePath, daemonArgs(homeDir, proxyPort)...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
	return cmd.Start()
}
