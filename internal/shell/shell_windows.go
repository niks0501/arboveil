//go:build windows

package shell

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// Command returns an *exec.Cmd that runs cmdStr through cmd.exe /d /s /c without Go's
// Windows argv escaping mangling embedded quotes inside cmdStr.
func Command(cmdStr string) *exec.Cmd {
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = `C:\Windows\System32\cmd.exe`
	}
	cmd := exec.Command(comspec)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /d /s /c "%s"`, comspec, cmdStr),
	}
	return cmd
}
