//go:build !windows

package supervisor

import (
	"errors"
	"fmt"
	"io"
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
	// groups holds what shows each group is still the one started.
	groups map[int]*members
	closed bool
}

func newWorktreeJob() (*WorktreeJob, error) {
	return &WorktreeJob{}, nil
}

func (j *WorktreeJob) addPGID(pgid int, identity string) {
	j.mu.Lock()
	j.pgids = append(j.pgids, pgid)
	if j.groups == nil {
		j.groups = map[int]*members{}
	}
	j.groups[pgid] = &members{root: process{pgid, identity}, group: pgid}
	j.mu.Unlock()
}

// signalGroup signals a group, as found in the listing all, only while a member
// shown to be ours is in it. sent is false once there is none, or the group is
// gone. Signal 0 asks the listing alone.
func (j *WorktreeJob) signalGroup(all []procInfo, pgid int, sig syscall.Signal) (sent bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m := j.groups[pgid]
	if m == nil || m.group != pgid {
		return false, nil
	}
	if !m.holds(all) {
		m.group = 0
		return false, nil
	}
	m.record(all)
	if sig == 0 {
		return true, nil
	}
	return m.send(sig)
}

func (j *WorktreeJob) Terminate() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	pgids := append([]int(nil), j.pgids...)
	j.mu.Unlock()

	all, err := listProcesses()
	if err != nil {
		return err
	}
	var termErrs []error
	var live []int
	for _, pgid := range pgids {
		if pgid <= 1 {
			termErrs = append(termErrs, fmt.Errorf("refusing to terminate invalid process group %d", pgid))
			continue
		}
		sent, err := j.signalGroup(all, pgid, syscall.SIGTERM)
		if err != nil {
			termErrs = append(termErrs, fmt.Errorf("SIGTERM process group %d: %w", pgid, err))
		}
		if sent {
			live = append(live, pgid)
		}
	}

	if len(live) > 0 {
		deadline := time.Now().Add(2 * time.Second)
		for len(live) > 0 && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
			all, err := listProcesses()
			if err != nil {
				continue
			}
			// A vanished group's number can be reused, so it is never signalled again.
			live = slices.DeleteFunc(live, func(pgid int) bool {
				sent, _ := j.signalGroup(all, pgid, 0)
				return !sent
			})
		}
		if len(live) > 0 {
			all, err := listProcesses()
			if err != nil {
				termErrs = append(termErrs, err)
			}
			for _, pgid := range live {
				if _, err := j.signalGroup(all, pgid, syscall.SIGKILL); err != nil {
					termErrs = append(termErrs, fmt.Errorf("SIGKILL process group %d: %w", pgid, err))
				}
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
	job      *WorktreeJob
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
		job:      job,
		cmd:      cmd,
		pid:      pid,
		identity: started.identity,
		stdoutR:  stdoutR,
		stderrR:  stderrR,
		done:     make(chan struct{}),
	}

	go func() {
		defer close(mp.done)
		// Before the shell is reaped its number can be no other group's, so what
		// it left there is ours.
		awaitExit(pid)
		if all, err := listProcesses(); err == nil {
			job.mu.Lock()
			job.groups[pid].record(all)
			job.mu.Unlock()
		}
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
	all, err := listProcesses()
	if err != nil {
		return err
	}
	_, err = p.job.signalGroup(all, p.pid, syscall.SIGKILL)
	return err
}

// IsPIDAlive reports whether pid is running on POSIX.
func IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
