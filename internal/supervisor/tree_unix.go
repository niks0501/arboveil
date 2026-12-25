//go:build !windows

package supervisor

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Tree is one foreground command and every process it starts.
type Tree struct {
	pid      int
	ownGroup bool
	guard    *exec.Cmd
	guardIn  io.WriteCloser
}

// Interactive reports whether we run in the foreground of a controlling
// terminal, which then delivers Ctrl+C to the whole tree. The child may read
// that terminal even when stdin is a pipe, as a pager does.
func Interactive(io.Reader) bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	pgrp, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == syscall.Getpgrp()
}

// guardScript kills the group if arboveil dies without saying it is done. A
// harness that SIGKILLs arboveil's process group would otherwise miss a child
// that has a group of its own.
const guardScript = `read -r _ || { kill -s TERM -- "-$1"; sleep 2; kill -s KILL -- "-$1"; }`

// StartTree starts cmd. With ownGroup the child leads a new process group that
// can be torn down as one. Without it the child stays in the terminal's
// foreground group, so it can still read the terminal and be suspended.
func StartTree(cmd *exec.Cmd, ownGroup bool) (*Tree, error) {
	if ownGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t := &Tree{pid: cmd.Process.Pid, ownGroup: ownGroup}
	if ownGroup {
		guard := exec.Command("/bin/sh", "-c", guardScript, "arboveil-exec-guard", strconv.Itoa(t.pid))
		guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, err := guard.StdinPipe()
		if err == nil {
			err = guard.Start()
		}
		if err != nil {
			_ = t.Kill()
			_ = cmd.Wait()
			return nil, err
		}
		t.guard, t.guardIn = guard, in
	}
	return t, nil
}

// Signal forwards sig to the child's group. A shared terminal group gets only
// SIGTERM through Kill; the terminal delivers the rest.
func (t *Tree) Signal(sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok && t.ownGroup {
		_ = syscall.Kill(-t.pid, s)
	}
}

// Kill sends SIGTERM to the whole tree, then SIGKILL two seconds later.
func (t *Tree) Kill() error {
	var err error
	if t.ownGroup {
		err = (&WorktreeJob{pgids: []int{t.pid}}).Terminate()
	} else {
		err = killDescendants(t.pid)
	}
	t.Release()
	return err
}

// StopLeftovers only stands the guard down here: exec calls it for a child that
// shared our group, whose survivors cannot be found once it has exited.
func (t *Tree) StopLeftovers() { t.Release() }

// Release stands the guard down, leaving whatever still runs alone.
func (t *Tree) Release() {
	if t.guard == nil {
		return
	}
	_, _ = io.WriteString(t.guardIn, "done\n")
	_ = t.guardIn.Close()
	_ = t.guard.Wait()
	t.guard = nil
}

// killDescendants is for a child sharing our group, where signalling the group
// would hit arboveil and its caller too.
func killDescendants(root int) error {
	// Read the tree before signalling: children of a dead parent are reparented.
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	children := map[int][]int{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	pids := []int{root}
	for i := 0; i < len(pids); i++ {
		pids = append(pids, children[pids[i]]...)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	time.Sleep(2 * time.Second)
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return err
}

// ExitCode is the status a finished command reports: 128 plus the signal number
// when a signal ended it, as shells do.
func ExitCode(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return state.ExitCode()
}

// Orphan identifies a service process recorded by an earlier daemon.
type Orphan struct {
	PID       int
	StartedAt string
}

// ReapOrphans terminates the process groups of services that outlived their
// daemon. A PID can be reused, so a group is signalled only while its leader
// still has the recorded start time.
func ReapOrphans(orphans []Orphan) error {
	job := &WorktreeJob{}
	for _, o := range orphans {
		if isRecordedLeader(o) {
			job.addPGID(o.PID)
		}
	}
	return job.Terminate()
}

// startTolerance covers the one-second precision of boot time and ps.
const startTolerance = 2 * time.Second

func isRecordedLeader(o Orphan) bool {
	recorded, err := time.Parse(time.RFC3339Nano, o.StartedAt)
	if err != nil || o.PID <= 1 || o.PID == syscall.Getpgrp() {
		return false
	}
	pgid, started, err := processStart(o.PID)
	return err == nil && pgid == o.PID && started.Sub(recorded).Abs() <= startTolerance
}
