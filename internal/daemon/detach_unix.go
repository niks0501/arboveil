//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"

	"github.com/niks0501/arboveil/internal/supervisor"
)

func startDetachedDaemon(exePath, homeDir string, proxyPort int) error {
	cmd := exec.Command(exePath, daemonArgs(homeDir, proxyPort)...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	// Without an exec's mark the daemon outlives the command that started it.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, supervisor.MarkPrefix)
	}), supervisor.DetachedEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
	return cmd.Start()
}
