package supervisor

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// pidsWithEnv lists the processes we may inspect whose environment holds entry.
func pidsWithEnv(entry string) ([]int, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var found []int
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		// Another user's process cannot be read, and is not one of ours.
		env, err := os.ReadFile("/proc/" + d.Name() + "/environ")
		if err == nil && slices.Contains(strings.Split(string(env), "\x00"), entry) {
			found = append(found, pid)
		}
	}
	return found, nil
}

// processIdentity reads what tells pid apart from a later process given the same
// number: the boot and the start time in clock ticks since it. Wall-clock time
// would move when the clock is stepped. A missing process is os.ErrNotExist.
func processIdentity(pid int) (pgid int, identity string, err error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, syscall.ESRCH) {
		err = os.ErrNotExist
	}
	if err != nil {
		return 0, "", err
	}
	// The command name may contain spaces and parentheses; fields follow the last one.
	fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
	if len(fields) < 20 {
		return 0, "", fmt.Errorf("short stat for process %d", pid)
	}
	if pgid, err = strconv.Atoi(fields[2]); err != nil {
		return 0, "", err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		// Not ErrNotExist: the process is there.
		return 0, "", fmt.Errorf("read boot id: %v", err)
	}
	return pgid, strings.TrimSpace(string(boot)) + "/" + fields[19], nil
}
