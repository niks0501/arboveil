package supervisor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// adoptOrphans does nothing: macOS hands every orphan to launchd.
func adoptOrphans() error { return nil }

func reapAdopted(...int) {}

// awaitExit returns once pid has ended, leaving it unreaped.
func awaitExit(pid int) {
	kq, err := unix.Kqueue()
	if err != nil {
		return
	}
	defer unix.Close(kq)
	// Registering one that has already ended fails, which is as good.
	watch := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD, Fflags: unix.NOTE_EXIT}}
	for {
		if _, err := unix.Kevent(kq, watch, make([]unix.Kevent_t, 1), nil); err != unix.EINTR {
			return
		}
	}
}

// Process states in <sys/proc.h>.
const (
	stopped = 4 // SSTOP
	zombie  = 5 // SZOMB
)

func processFrom(kp *unix.KinfoProc) procInfo {
	started := kp.Proc.P_starttime
	return procInfo{
		stopped:  kp.Proc.P_stat == stopped,
		pid:      int(kp.Proc.P_pid),
		ppid:     int(kp.Eproc.Ppid),
		pgid:     int(kp.Eproc.Pgid),
		identity: fmt.Sprintf("%d.%06d", started.Sec, started.Usec),
	}
}

func listProcesses() ([]procInfo, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	found := make([]procInfo, 0, len(all))
	for i := range all {
		if all[i].Proc.P_stat != zombie {
			found = append(found, processFrom(&all[i]))
		}
	}
	return found, nil
}

// readProcess identifies pid by its start time. A process that is missing, or
// has ended and awaits its parent, is os.ErrNotExist.
func readProcess(pid int) (procInfo, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		// The sysctl answers a missing process with a short read, not ESRCH.
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			err = os.ErrNotExist
		}
		return procInfo{}, err
	}
	if kp.Proc.P_stat == zombie || int(kp.Proc.P_pid) != pid {
		return procInfo{}, os.ErrNotExist
	}
	return processFrom(kp), nil
}

// procArgs splits what the kernel keeps of an exec: the program's path, its
// arguments and, apart from them, its environment.
func procArgs(pid int) (path string, env []string) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 4 {
		return "", nil
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	exe, rest, _ := bytes.Cut(raw[4:], []byte{0})
	fields := bytes.Split(bytes.TrimLeft(rest, "\x00"), []byte{0})
	for i := argc; i < len(fields) && len(fields[i]) > 0; i++ {
		env = append(env, string(fields[i]))
	}
	return string(exe), env
}

// environment is nil for a process we may not inspect.
func environment(pid int) []string {
	_, env := procArgs(pid)
	return env
}

func executable(pid int) string {
	path, _ := procArgs(pid)
	return path
}

// hiddenMember is always false: the listing here is complete, and EPERM for a
// group can mean only that what is left in it awaits its parent.
func hiddenMember(error) bool { return false }

// ownImages identifies arboveil's program. A process is known here by the path
// it was started from, so ours is too: both then name the same file, even one an
// upgrade put there.
func ownImages() ([]os.FileInfo, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	installed, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return []os.FileInfo{installed}, nil
}
