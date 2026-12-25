package supervisor

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// adoptOrphans makes a descendant whose parent exits our child instead of
// init's, so it stays findable however it detached.
func adoptOrphans() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

func listProcesses() ([]procInfo, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var found []procInfo
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		// One that cannot be read has just ended.
		if p, err := readProcess(pid); err == nil {
			found = append(found, p)
		}
	}
	return found, nil
}

// readProcess identifies pid by the boot and its start time in clock ticks
// since it: wall-clock time would move when the clock is stepped. A process that
// is missing, or has ended and awaits its parent, is os.ErrNotExist.
func readProcess(pid int) (procInfo, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, syscall.ESRCH) {
		err = os.ErrNotExist
	}
	if err != nil {
		return procInfo{}, err
	}
	// The command name may contain spaces and parentheses; fields follow the last one.
	fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
	if len(fields) < 20 {
		return procInfo{}, fmt.Errorf("short stat for process %d", pid)
	}
	if fields[0] == "Z" {
		return procInfo{}, os.ErrNotExist
	}
	p := procInfo{pid: pid, stopped: fields[0] == "T"}
	if p.ppid, err = strconv.Atoi(fields[1]); err != nil {
		return procInfo{}, err
	}
	if p.pgid, err = strconv.Atoi(fields[2]); err != nil {
		return procInfo{}, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		// Not ErrNotExist: the process is there.
		return procInfo{}, fmt.Errorf("read boot id: %v", err)
	}
	p.identity = strings.TrimSpace(string(boot)) + "/" + fields[19]
	return p, nil
}

// environment is nil for a process we may not inspect.
func environment(pid int) []string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil
	}
	return strings.Split(string(raw), "\x00")
}

func executable(pid int) string { return fmt.Sprintf("/proc/%d/exe", pid) }
