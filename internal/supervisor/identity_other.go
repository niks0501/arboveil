//go:build !windows && !linux

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// pidsWithEnv lists the processes whose environment holds entry, which ps -E
// prints after the command line.
func pidsWithEnv(entry string) ([]int, error) {
	out, err := exec.Command("ps", "-A", "-E", "-ww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil, err
	}
	var found []int
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !slices.Contains(f[1:], entry) {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil && pid != os.Getpid() {
			found = append(found, pid)
		}
	}
	return found, nil
}

// processIdentity reads pid's start time as ps prints it, to the second. A
// missing process is os.ErrNotExist.
func processIdentity(pid int) (pgid int, identity string, err error) {
	cmd := exec.Command("ps", "-o", "pgid=,lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0")
	out, err := cmd.Output()
	f := strings.Fields(string(out))
	var exit *exec.ExitError
	// ps exits 1 and prints nothing when no process matches.
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(f) == 0 {
		return 0, "", os.ErrNotExist
	}
	if err != nil {
		return 0, "", err
	}
	if len(f) != 6 {
		return 0, "", fmt.Errorf("unexpected ps output for process %d", pid)
	}
	pgid, err = strconv.Atoi(f[0])
	return pgid, strings.Join(f[1:], " "), err
}
