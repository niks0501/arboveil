//go:build windows

package supervisor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tree is one foreground command and every process it starts.
type Tree struct{ job *WorktreeJob }

// Interactive reports whether stdin is a console, which delivers Ctrl+C to the
// whole tree by itself.
func Interactive(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// StartTree starts cmd inside its own kill-on-close Job Object. ownGroup only
// matters on POSIX: a Job Object never takes the console away from a child.
func StartTree(cmd *exec.Cmd, ownGroup bool) (*Tree, error) {
	job, err := newWorktreeJob()
	if err != nil {
		return nil, err
	}
	// The job allows no breakaway, so nothing can ask its way out of being stopped.
	// Suspended until assigned, so no grandchild can start outside the job.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		_ = job.Terminate()
		return nil, err
	}
	if err := assignAndResume(job.handle, uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = job.Terminate()
		return nil, err
	}
	return &Tree{job: job}, nil
}

func setJobLimits(job windows.Handle, flags uint32) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = flags
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return fmt.Errorf("SetInformationJobObject failed: %w", err)
	}
	return nil
}

func assignAndResume(job windows.Handle, pid uint32) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("OpenProcess failed: %w", err)
	}
	defer windows.CloseHandle(proc)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		return fmt.Errorf("AssignProcessToJobObject failed: %w", err)
	}
	// os/exec closes the primary thread handle, so find the thread again.
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("thread snapshot failed: %w", err)
	}
	defer windows.CloseHandle(snap)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return fmt.Errorf("OpenThread failed: %w", err)
		}
		defer windows.CloseHandle(thread)
		if _, err := windows.ResumeThread(thread); err != nil {
			return fmt.Errorf("ResumeThread failed: %w", err)
		}
		return nil
	}
	return errors.New("child has no thread to resume")
}

// Signal does nothing: Windows has already delivered the console event to every
// process sharing the console.
func (t *Tree) Signal(os.Signal) {}

func (t *Tree) Kill() error {
	spared, err := stopAllButDaemons(t.job)
	if !spared {
		// The atomic stop covers whatever could not be listed.
		return t.job.Terminate()
	}
	// Terminating or closing the job as it stands would take the daemon too.
	t.Release()
	return err
}

func independentName(pid uint32) (*uint16, error) {
	return windows.UTF16PtrFromString(fmt.Sprintf(`Local\arboveil-daemon-%d`, pid))
}

// DeclareIndependent marks this process as a daemon that cancelling an exec
// leaves running. The mark lasts as long as the process.
func DeclareIndependent() error {
	name, err := independentName(uint32(os.Getpid()))
	if err != nil {
		return err
	}
	if _, err := windows.CreateEvent(nil, 1, 0, name); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return fmt.Errorf("declare daemon: %w", err)
	}
	return nil
}

// isDaemon requires both the declaration and our own executable, so another
// program cannot spare itself by creating the event.
func isDaemon(proc windows.Handle, pid uint32) bool {
	name, err := independentName(pid)
	if err != nil {
		return false
	}
	event, err := windows.OpenEvent(windows.SYNCHRONIZE, false, name)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(event)
	var buf [windows.MAX_LONG_PATH]uint16
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(proc, 0, &buf[0], &size) != nil {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	a, errA := os.Stat(self)
	b, errB := os.Stat(windows.UTF16ToString(buf[:size]))
	return errA == nil && errB == nil && os.SameFile(a, b)
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func jobPIDs(job windows.Handle) ([]uint32, error) {
	// JOBOBJECT_BASIC_PROCESS_ID_LIST with room for a large test run.
	var list struct {
		assigned, listed uint32
		pids             [4096]uintptr
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
		return nil, fmt.Errorf("list job processes: %w", err)
	}
	out := make([]uint32, min(int(list.listed), len(list.pids)))
	for i := range out {
		out[i] = uint32(list.pids[i])
	}
	return out, nil
}

// stopAllButDaemons reports whether the job holds a daemon to spare. Without
// one it stops nothing, leaving the atomic job termination to the caller.
func stopAllButDaemons(j *WorktreeJob) (spared bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return false, nil
	}
	// Repeat: what is being stopped can still start processes.
	var failed []error
	for range 20 {
		pids, err := jobPIDs(j.handle)
		if err != nil {
			return spared, err
		}
		failed = nil
		var others []windows.Handle
		for _, pid := range pids {
			proc, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
			if err != nil {
				// ERROR_INVALID_PARAMETER is a process that has already ended.
				if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
					failed = append(failed, fmt.Errorf("open process %d: %w", pid, err))
				}
				continue
			}
			// The number may have been reused since the list was read.
			var inJob int32
			ok, _, callErr := procIsProcessInJob.Call(uintptr(proc), uintptr(j.handle), uintptr(unsafe.Pointer(&inJob)))
			switch {
			case ok == 0:
				failed = append(failed, fmt.Errorf("check process %d: %w", pid, callErr))
			case inJob == 0:
			case isDaemon(proc, pid):
				spared = true
			default:
				others = append(others, proc)
				continue
			}
			_ = windows.CloseHandle(proc)
		}
		if spared {
			for _, proc := range others {
				_ = windows.TerminateProcess(proc, 1)
			}
		}
		for _, proc := range others {
			_ = windows.CloseHandle(proc)
		}
		if !spared || len(others) == 0 && len(failed) == 0 {
			return spared, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return spared, errors.Join(append(failed, errors.New("processes kept running while the tree was being stopped"))...)
}

// HandsOffTerminal is false: the console has no foreground to pass on.
func HandsOffTerminal(io.Reader) bool { return false }

// Close has no terminal to take back.
func (t *Tree) Close() {}

// EndedByInterrupt is false: a Windows exit status names no signal.
func EndedByInterrupt(*os.ProcessState) bool { return false }

// SharesTerminal is false: a Job Object leaves the console with every process.
func SharesTerminal() bool { return false }

// Release lets processes the command left behind on purpose keep running after
// a normal exit.
func (t *Tree) Release() {
	t.job.mu.Lock()
	defer t.job.mu.Unlock()
	if t.job.closed {
		return
	}
	// Closing the handle with the flag still set would kill them.
	if setJobLimits(t.job.handle, 0) == nil {
		_ = windows.CloseHandle(t.job.handle)
		t.job.closed, t.job.handle = true, 0
	}
}

func ExitCode(state *os.ProcessState) int { return state.ExitCode() }

// ReapOrphans has nothing to do on Windows: each service's Job Object closes
// with the daemon that held it, which kills the tree.
func ReapOrphans([]Orphan) ([]Orphan, error) { return nil, nil }
