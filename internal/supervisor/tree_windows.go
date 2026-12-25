//go:build windows

package supervisor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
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
	// Breakaway lets a daemon started on purpose, such as arboveil's own,
	// leave the tree instead of dying with it.
	if err := setJobLimits(job.handle, windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE|windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK); err != nil {
		_ = job.Terminate()
		return nil, err
	}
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

// Kill terminates the whole tree.
func (t *Tree) Kill() error { return t.job.Terminate() }

// StopLeftovers ends whatever outlived a command that has already exited.
func (t *Tree) StopLeftovers() { _ = t.job.Terminate() }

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

// ExitCode is the status a finished command reports.
func ExitCode(state *os.ProcessState) int { return state.ExitCode() }

// Orphan identifies a service process recorded by an earlier daemon.
type Orphan struct {
	PID       int
	StartedAt string
}

// ReapOrphans has nothing to do on Windows: each service's Job Object closes
// with the daemon that held it, which kills the tree.
func ReapOrphans([]Orphan) error { return nil }
