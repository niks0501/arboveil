//go:build !windows

package shell

import "os/exec"

// Command returns an *exec.Cmd executing cmdStr via sh -c on POSIX systems.
func Command(cmdStr string) *exec.Cmd {
	return exec.Command("sh", "-c", cmdStr)
}
