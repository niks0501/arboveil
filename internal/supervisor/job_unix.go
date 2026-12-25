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
	if ours, err := m.claim(&all); !ours {
		return false, err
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

	all, err := listing()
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
			all, err := listing()
			if err != nil {
				continue
			}
			// A vanished group's number can be reused, so it is never signalled again.
			live = slices.DeleteFunc(live, func(pgid int) bool {
				sent, err := j.signalGroup(all, pgid, 0)
				return !sent && err == nil
			})
		}
		if len(live) > 0 {
			// Without a listing nothing shows the groups gone, so they are kept.
			if all, err := listing(); err != nil {
				termErrs = append(termErrs, err)
			} else {
				for _, pgid := range live {
					if _, err := j.signalGroup(all, pgid, syscall.SIGKILL); err != nil {
						termErrs = append(termErrs, fmt.Errorf("SIGKILL process group %d: %w", pgid, err))
					}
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
	job.mu.Lock()
	job.groups[pid].unreaped = true
	job.mu.Unlock()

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
		awaitExit(pid)
		job.mu.Lock()
		job.groups[pid].leaderEnded()
		job.mu.Unlock()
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
	p.job.mu.Lock()
	// Until its shell is reaped the number can be no other group's, so the whole
	// group can be signalled without listing it.
	if p.job.groups[p.pid].unreaped {
		err := syscall.Kill(-p.pid, syscall.SIGKILL)
		p.job.mu.Unlock()
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	p.job.mu.Unlock()
	all, err := listing()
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
