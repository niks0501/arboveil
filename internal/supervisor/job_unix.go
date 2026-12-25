//go:build !windows

package supervisor

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"time"
)

// WorktreeJob tracks all POSIX process groups started for one worktree.
type WorktreeJob struct {
	mu    sync.Mutex
	pgids []int
	// leaders holds each group's identity, to notice its number being reused.
	leaders map[int]string
	closed  bool
}

func newWorktreeJob() (*WorktreeJob, error) {
	return &WorktreeJob{}, nil
}

func (j *WorktreeJob) addPGID(pgid int, identity string) {
	j.mu.Lock()
	j.pgids = append(j.pgids, pgid)
	if j.leaders == nil {
		j.leaders = map[int]string{}
	}
	j.leaders[pgid] = identity
	j.mu.Unlock()
}

func (j *WorktreeJob) Terminate() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	pgids := append([]int(nil), j.pgids...)
	leaders := maps.Clone(j.leaders)
	j.mu.Unlock()
	replaced := func(pgid int) bool { return process{pgid, leaders[pgid]}.replaced() }

	var termErrs []error
	var live []int
	for _, pgid := range pgids {
		if pgid <= 1 {
			termErrs = append(termErrs, fmt.Errorf("refusing to terminate invalid process group %d", pgid))
			continue
		}
		if replaced(pgid) {
			continue
		}
		if err := syscall.Kill(-pgid, syscall.SIGTERM); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				termErrs = append(termErrs, fmt.Errorf("SIGTERM process group %d: %w", pgid, err))
			}
			continue
		}
		live = append(live, pgid)
	}

	if len(live) > 0 {
		deadline := time.Now().Add(2 * time.Second)
		for len(live) > 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			// A vanished group's number can be reused, so it is never signalled again.
			live = slices.DeleteFunc(live, func(pgid int) bool {
				return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) || replaced(pgid)
			})
		}
		for _, pgid := range live {
			if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				termErrs = append(termErrs, fmt.Errorf("SIGKILL process group %d: %w", pgid, err))
			}
		}
	}

	if err := errors.Join(termErrs...); err != nil {
		return err
	}
	j.mu.Lock()
	j.closed = true
	j.mu.Unlock()
	return nil
}

type managedProcess struct {
	cmd      *exec.Cmd
	pid      int
	identity string
	stdoutR  io.ReadCloser
	stderrR  io.ReadCloser
	done     chan struct{}
	exitCode int
}

func startManagedProcess(job *WorktreeJob, command, dir string, env []string) (*managedProcess, error) {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutR, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrR, err := cmd.StderrPipe()
	if err != nil {
		_ = stdoutR.Close()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = stdoutR.Close()
		_ = stderrR.Close()
		return nil, err
	}
	pid := cmd.Process.Pid
	// Empty when unreadable: such a process is never reaped by a later daemon.
	started, _ := readProcess(pid)
	job.addPGID(pid, started.identity)

	mp := &managedProcess{
		cmd:      cmd,
		pid:      pid,
		identity: started.identity,
		stdoutR:  stdoutR,
		stderrR:  stderrR,
		done:     make(chan struct{}),
	}

	go func() {
		defer close(mp.done)
		err := cmd.Wait()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				mp.exitCode = ee.ExitCode()
			} else {
				mp.exitCode = -1
			}
		}
	}()

	return mp, nil
}

func (p *managedProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *managedProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *managedProcess) PID() int              { return p.pid }
func (p *managedProcess) Identity() string      { return p.identity }
func (p *managedProcess) Done() <-chan struct{} { return p.done }
func (p *managedProcess) ExitCode() int         { return p.exitCode }

func (p *managedProcess) Kill() error {
	if p.pid > 0 && !(process{p.pid, p.identity}).replaced() {
		return syscall.Kill(-p.pid, syscall.SIGKILL)
	}
	return nil
}

// IsPIDAlive reports whether pid is running on POSIX.
func IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
