package supervisor

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// adoptOrphans makes a descendant whose parent exits our child instead of
// init's, so it stays findable however it detached.
func adoptOrphans() error { return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

// reapAdopted waits for the ended children that are ours only by adoption,
// leaving those in keep to whoever waits for them.
func reapAdopted(keep ...int) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil || slices.Contains(keep, pid) {
			continue
		}
		if fields, err := statFields(pid); err == nil && fields[0] == "Z" && fields[1] == strconv.Itoa(os.Getpid()) {
			_, _ = unix.Wait4(pid, nil, unix.WNOHANG, nil)
		}
	}
}

// awaitExit returns once pid has ended, leaving it unreaped.
func awaitExit(pid int) {
	for unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil) == unix.EINTR {
	}
}

// statFields is what /proc says of pid from its state on.
func statFields(pid int) ([]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, syscall.ESRCH) {
		err = os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	// The command name may contain spaces and parentheses; fields follow the last one.
	fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
	if len(fields) < 20 {
		return nil, fmt.Errorf("short stat for process %d", pid)
	}
	return fields, nil
}

var bootID = sync.OnceValues(func() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(raw)), err
})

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
		p, err := readProcess(pid)
		switch {
		case err == nil:
			found = append(found, p)
		// Ended since the listing, or another user's and hidden from us.
		case errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission):
		default:
			return nil, err
		}
	}
	return found, nil
}

// hiddenMember reports that a probe of a group found members no listing need
// show: hidepid hides another user's processes, and signalling them is refused.
func hiddenMember(probe error) bool { return errors.Is(probe, syscall.EPERM) }

// readProcess identifies pid by the boot and its start time in clock ticks
// since it: wall-clock time would move when the clock is stepped. A process that
// is missing, or has ended and awaits its parent, is os.ErrNotExist.
func readProcess(pid int) (procInfo, error) {
	fields, err := statFields(pid)
	if err != nil {
		return procInfo{}, err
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
	boot, err := bootID()
	if err != nil {
		// Not ErrNotExist: the process is there.
		return procInfo{}, fmt.Errorf("read boot id: %v", err)
	}
	p.identity = boot + "/" + fields[19]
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

// ownImages identifies arboveil's program: the image running, which an upgrade
// leaves at no path, and the file now where it was started from, which a daemon
// started since the upgrade runs.
func ownImages() ([]os.FileInfo, error) {
	running, err := os.Stat("/proc/self/exe")
	if err != nil {
		return nil, err
	}
	images := []os.FileInfo{running}
	if path, err := os.Executable(); err == nil {
		if installed, err := os.Stat(path); err == nil {
			images = append(images, installed)
		}
	}
	return images, nil
}
