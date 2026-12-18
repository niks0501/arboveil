//go:build !windows

package supervisor

import (
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// WorktreeJob tracks all POSIX process groups started for one worktree.
type WorktreeJob struct {
	mu     sync.Mutex
	pgids  []int
	closed bool
}

func newWorktreeJob() (*WorktreeJob, error) {
	return &WorktreeJob{}, nil
}

func (j *WorktreeJob) addPGID(pgid int) {
	j.mu.Lock()
	j.pgids = append(j.pgids, pgid)
	j.mu.Unlock()
}

func (j *WorktreeJob) Terminate() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	pgids := append([]int(nil), j.pgids...)
	j.mu.Unlock()

	for _, pgid := range pgids {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pgid := range pgids {
			if syscall.Kill(-pgid, 0) == nil {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, pgid := range pgids {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	return nil
}

type managedProcess struct {
	cmd      *exec.Cmd
	pid      int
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
	job.addPGID(pid)

	mp := &managedProcess{
		cmd:     cmd,
		pid:     pid,
		stdoutR: stdoutR,
		stderrR: stderrR,
		done:    make(chan struct{}),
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
func (p *managedProcess) Done() <-chan struct{} { return p.done }
func (p *managedProcess) ExitCode() int         { return p.exitCode }

func (p *managedProcess) Kill() error {
	if p.pid > 0 {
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
