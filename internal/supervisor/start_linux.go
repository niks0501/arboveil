package supervisor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// clockTicks is USER_HZ, the unit of /proc start times; Linux fixes it at 100 on
// every architecture Arboveil ships.
const clockTicks = 100

func processStart(pid int) (pgid int, started time.Time, err error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, time.Time{}, err
	}
	// The command name may contain spaces and parentheses; fields follow the last one.
	fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
	if len(fields) < 20 {
		return 0, time.Time{}, fmt.Errorf("short stat for process %d", pid)
	}
	pgid, err = strconv.Atoi(fields[2])
	if err != nil {
		return 0, time.Time{}, err
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, time.Time{}, err
	}
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, time.Time{}, err
	}
	for _, line := range strings.Split(string(stat), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return 0, time.Time{}, err
			}
			return pgid, time.Unix(boot, 0).Add(time.Duration(ticks) * time.Second / clockTicks), nil
		}
	}
	return 0, time.Time{}, fmt.Errorf("no boot time in /proc/stat")
}
