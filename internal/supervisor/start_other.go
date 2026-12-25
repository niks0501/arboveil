//go:build !windows && !linux

package supervisor

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func processStart(pid int) (pgid int, started time.Time, err error) {
	cmd := exec.Command("ps", "-o", "pgid=,lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0")
	out, err := cmd.Output()
	if err != nil {
		return 0, time.Time{}, err
	}
	f := strings.Fields(string(out))
	if len(f) != 6 {
		return 0, time.Time{}, fmt.Errorf("unexpected ps output for process %d", pid)
	}
	pgid, err = strconv.Atoi(f[0])
	if err != nil {
		return 0, time.Time{}, err
	}
	started, err = time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(f[1:], " "))
	return pgid, started, err
}
