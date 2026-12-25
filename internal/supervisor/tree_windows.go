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
type Tree struct {
	job  *WorktreeJob
	root uint32
	// console is set when the command reads a console we share with it.
	console bool
}

// ErrStarted marks a failure that came after the command had begun to run.
var ErrStarted = errors.New("the command had started")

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

// StartTree starts cmd inside its own kill-on-close Job Object, which already
// stops the tree should we die, so guard is never called.
func StartTree(cmd *exec.Cmd, _ func(Owned) error) (*Tree, error) {
	job, err := newWorktreeJob()
	if err != nil {
		return nil, err
	}
	// The job allows no breakaway, so nothing can ask its way out of being stopped.
	// Suspended until assigned, so no grandchild can start outside the job.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	cmd.Env = withoutDetached(cmd.Environ())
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
	return &Tree{job: job, root: uint32(cmd.Process.Pid), console: cmd.Stdin != nil && Interactive(cmd.Stdin)}, nil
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

// Typed reports whether an interrupt came from a console the command reads.
func (t *Tree) Typed() bool { return t.console }

// ProcessIdentity is empty: on Windows an open process handle already keeps its
// number from naming another process.
func ProcessIdentity(int) string { return "" }

func (t *Tree) Kill() error {
	spared, err := stopAllButDaemons(t.job, t.root)
	if !spared {
		// The atomic stop also ends what started since the job was listed.
		return errors.Join(err, t.job.Terminate())
	}
	// Terminating or closing the job as it stands would take the daemon too.
	return errors.Join(err, t.Release())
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
// program cannot spare itself by creating the event. An error means it could not
// be told.
func isDaemon(proc windows.Handle, pid uint32) (bool, error) {
	name, err := independentName(pid)
	if err != nil {
		return false, err
	}
	event, err := windows.OpenEvent(windows.SYNCHRONIZE, false, name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_ = windows.CloseHandle(event)
	var buf [windows.MAX_LONG_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(proc, 0, &buf[0], &size); err != nil {
		return false, err
	}
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	a, errA := os.Stat(self)
	b, errB := os.Stat(windows.UTF16ToString(buf[:size]))
	if err := errors.Join(errA, errB); err != nil {
		return false, err
	}
	return os.SameFile(a, b), nil
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func jobPIDs(job windows.Handle) ([]uint32, error) {
	// JOBOBJECT_BASIC_PROCESS_ID_LIST: two counts, then the numbers.
	const counts = 8
	for room := 1024; ; {
		raw := make([]uint64, (counts+room*int(unsafe.Sizeof(uintptr(0)))+7)/8)
		head := (*[2]uint32)(unsafe.Pointer(&raw[0]))
		err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&raw[0])), uint32(len(raw)*8), nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) && room < 1<<20 {
			room *= 4
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list job processes: %w", err)
		}
		list := unsafe.Slice((*uintptr)(unsafe.Add(unsafe.Pointer(&raw[0]), counts)), min(int(head[1]), room))
		out := make([]uint32, len(list))
		for i, pid := range list {
			out[i] = uint32(pid)
		}
		return out, nil
	}
}

// listJob is jobPIDs, replaced by tests of a job that cannot be listed.
var listJob = jobPIDs

// stopAllButDaemons reports whether the job must be spared its atomic
// termination: it holds a daemon, or a process that could not be told from one.
// Otherwise it stops nothing.
func stopAllButDaemons(j *WorktreeJob, root uint32) (spared bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return false, nil
	}
	// Repeat: what is being stopped can still start processes, and a listing
	// that failed may work next time.
	var failed []error
	var listed error
	for range 20 {
		var pids []uint32
		if pids, listed = listJob(j.handle); listed != nil {
			time.Sleep(50 * time.Millisecond)
			continue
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
			var daemon bool
			var unknown error
			if ok != 0 && inJob != 0 && pid != root {
				daemon, unknown = isDaemon(proc, pid)
			}
			switch {
			case ok == 0:
				failed = append(failed, fmt.Errorf("check process %d: %w", pid, callErr))
			case inJob == 0:
			case unknown != nil:
				spared = true
				failed = append(failed, fmt.Errorf("inspect process %d: %w", pid, unknown))
			case daemon:
				spared = true
			default:
				others = append(others, proc)
				continue
			}
			_ = windows.CloseHandle(proc)
		}
		// One that could not be inspected may be a daemon: no atomic stop then.
		spared = spared || len(failed) > 0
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
	// A job that cannot be listed may hold a daemon as well.
	if listed != nil {
		return true, listed
	}
	return spared, errors.Join(append(failed, errors.New("processes kept running while the tree was being stopped"))...)
}

// Wait waits for the command: the Job Object needs no record of its group.
func (t *Tree) Wait(cmd *exec.Cmd) error { return cmd.Wait() }

// HoldsTerminal is false: the console has no foreground to pass on.
func (t *Tree) HoldsTerminal() bool { return false }

// Stop has nothing to do: the Job Object closed with its owner.
func (o Owned) Stop() error { return nil }

// Close has no terminal to take back.
func (t *Tree) Close() {}

// EndedByInterrupt is false: a Windows exit status names no signal.
func EndedByInterrupt(*os.ProcessState) bool { return false }

// Release lets processes the command left behind on purpose keep running after
// a normal exit.
func (t *Tree) Release() error {
	t.job.mu.Lock()
	defer t.job.mu.Unlock()
	if t.job.closed {
		return nil
	}
	// Closing the handle with the flag still set would kill them.
	if err := setJobLimits(t.job.handle, 0); err != nil {
		return fmt.Errorf("leave processes running: %w", err)
	}
	t.job.closed = true
	err := windows.CloseHandle(t.job.handle)
	t.job.handle = 0
	return err
}

func ExitCode(state *os.ProcessState) int { return state.ExitCode() }

// ReapOrphans has nothing to do on Windows: each service's Job Object closes
// with the daemon that held it, which kills the tree.
func ReapOrphans([]Orphan) ([]Orphan, error) { return nil, nil }
