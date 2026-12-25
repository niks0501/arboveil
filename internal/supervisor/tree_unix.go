//go:build !windows

package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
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
	// tty is set while the child's group holds the terminal's foreground.
	tty *os.File
	// mark is in the environment of everything the command starts, which finds
	// the processes that left its group or lost their parent.
	mark string
}

// MarkPrefix starts the variable naming a command's tree. A process meant to
// outlive every command, as arboveil's daemon is, must not inherit one.
const MarkPrefix = "ARBOVEIL_EXEC_"

// DeclareIndependent does nothing here: leaving MarkPrefix out of the daemon's
// environment is what keeps it.
func DeclareIndependent() error { return nil }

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

// handOffTerminal returns the terminal a child in its own group needs, so it can
// still prompt instead of being stopped by SIGTTIN. A piped stdout means another
// program in our group may be reading the terminal, so we keep it then.
func handOffTerminal() *os.File {
	if info, err := os.Stdout.Stat(); err != nil || info.Mode()&os.ModeNamedPipe != 0 {
		return nil
	}
	if !Interactive(nil) {
		return nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	return tty
}

// guardScript stops the tree if arboveil dies without saying it is done. A
// harness that SIGKILLs arboveil's process group would otherwise miss a child
// that has a group of its own. A group is left alone once gone, as its number
// could then be given to a stranger.
const guardScript = `read -r _ && exit
marked() {
  if [ -r /proc/self/environ ]; then
    grep -lszx "$mark=1" /proc/[0-9]*/environ 2>/dev/null | cut -d/ -f3
  else
    ps -A -E -ww -o pid=,command= | awk -v m=" $mark=1 " 'index($0 " ", m) { print $1 }'
  fi
}
mark=$2
for pid in $(marked); do kill -s TERM "$pid"; done
kill -s TERM -- "-$1"
for _ in 1 2 3 4 5 6 7 8 9 10; do sleep 0.2; kill -s 0 -- "-$1" || break; done
kill -s 0 -- "-$1" && kill -s KILL -- "-$1"
for pid in $(marked); do kill -s KILL "$pid"; done`

// StartTree starts cmd. With ownGroup the child leads a new process group that
// can be torn down as one. Without it the child stays in the terminal's
// foreground group, so it can still read the terminal and be suspended.
func StartTree(cmd *exec.Cmd, ownGroup bool) (*Tree, error) {
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	t := &Tree{ownGroup: ownGroup, mark: MarkPrefix + hex.EncodeToString(token[:])}
	// An outer exec's mark stays, so its cancellation still reaches this tree.
	cmd.Env = append(cmd.Environ(), t.mark+"=1")
	if ownGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if t.tty = handOffTerminal(); t.tty != nil {
			cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, int(t.tty.Fd())
		}
	}
	if err := cmd.Start(); err != nil {
		t.Close()
		return nil, err
	}
	t.pid = cmd.Process.Pid
	if ownGroup {
		guard := exec.Command("/bin/sh", "-c", guardScript, "arboveil-exec-guard", strconv.Itoa(t.pid), t.mark)
		guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, err := guard.StdinPipe()
		if err == nil {
			err = guard.Start()
		}
		if err != nil {
			_ = t.Kill()
			_ = cmd.Wait()
			t.Close()
			return nil, err
		}
		t.guard, t.guardIn = guard, in
	}
	return t, nil
}

// HoldsTerminal reports whether the child's group took the terminal, so Ctrl+C
// reaches it and not us.
func (t *Tree) HoldsTerminal() bool { return t.tty != nil }

// Close takes the terminal back. Call it once the command is over.
func (t *Tree) Close() {
	if t.tty == nil {
		return
	}
	// Taking the foreground from the background raises SIGTTOU unless ignored.
	signal.Ignore(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(int(t.tty.Fd()), unix.TIOCSPGRP, syscall.Getpgrp())
	signal.Reset(syscall.SIGTTOU)
	_ = t.tty.Close()
	t.tty = nil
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
	// A shared terminal group also holds arboveil and its caller, so only the
	// marked processes are signalled there.
	err := t.stopMarked()
	if t.ownGroup {
		err = errors.Join(err, (&WorktreeJob{pgids: []int{t.pid}}).Terminate())
	}
	t.Release()
	return err
}

// StopLeftovers ends whatever outlived a command that has already exited.
func (t *Tree) StopLeftovers() { _ = t.Kill() }

func (t *Tree) stopMarked() error {
	var errs []error
	// The second pass takes what was started while the first one ran.
	for range 2 {
		pids, err := pidsWithEnv(t.mark + "=1")
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		var procs []process
		for _, pid := range pids {
			if _, identity, err := processIdentity(pid); err == nil {
				procs = append(procs, process{pid, identity})
			}
		}
		errs = append(errs, stopProcesses(procs))
	}
	return errors.Join(errs...)
}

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

type process struct {
	pid      int
	identity string
}

func (p process) alive() bool {
	_, identity, err := processIdentity(p.pid)
	return err == nil && identity == p.identity
}

// stopProcesses checks each identity before each signal, as a number freed in
// the meantime may already belong to another process.
func stopProcesses(procs []process) error {
	if len(procs) == 0 {
		return nil
	}
	var errs []error
	signalAll := func(sig syscall.Signal) {
		for _, p := range procs {
			if !p.alive() {
				continue
			}
			if err := syscall.Kill(p.pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
				errs = append(errs, err)
			}
		}
	}
	signalAll(syscall.SIGTERM)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if !slices.ContainsFunc(procs, process.alive) {
			break
		}
	}
	signalAll(syscall.SIGKILL)
	return errors.Join(errs...)
}

// ExitCode is the status a finished command reports: 128 plus the signal number
// when a signal ended it, as shells do.
func ExitCode(state *os.ProcessState) int {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return state.ExitCode()
}

// ReapOrphans terminates the process groups of services that outlived their
// daemon. A PID can be reused, so a group is signalled only while its leader
// has the identity recorded at launch. It returns those it could not inspect or
// stop, for a later try.
func ReapOrphans(orphans []Orphan) (failed []Orphan, err error) {
	var errs []error
	var targets []Orphan
	job := &WorktreeJob{}
	for _, o := range orphans {
		if o.PID <= 1 || o.PID == syscall.Getpgrp() || o.Identity == "" {
			continue
		}
		pgid, identity, err := processIdentity(o.PID)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			failed, errs = append(failed, o), append(errs, err)
		case pgid == o.PID && identity == o.Identity:
			targets = append(targets, o)
			job.addPGID(o.PID)
		}
	}
	if err := job.Terminate(); err != nil {
		failed, errs = append(failed, targets...), append(errs, err)
	}
	return failed, errors.Join(errs...)
}
