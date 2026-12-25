//go:build !windows

package supervisor

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Tree is one foreground command and every process it starts.
type Tree struct {
	members  members
	ownGroup bool
	guard    *exec.Cmd
	guardIn  io.WriteCloser
	// tty is set while the child's group is given the terminal.
	tty  *os.File
	quit chan struct{}
	jobs sync.WaitGroup
}

// MarkPrefix starts the variable naming a command's tree. A process meant to
// outlive every command, as arboveil's daemon is, must not inherit one.
const MarkPrefix = "ARBOVEIL_EXEC_"

// DeclareIndependent does nothing here: leaving MarkPrefix out of the daemon's
// environment and giving it a session of its own is what keeps it.
func DeclareIndependent() error { return nil }

func foreground(f *os.File) bool {
	// The ioctl only answers for our own controlling terminal.
	pgrp, err := unix.IoctlGetInt(int(f.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == syscall.Getpgrp()
}

// Interactive reports whether stdin is the terminal we are in the foreground of,
// whose Ctrl+C then belongs to the program the user is typing at.
func Interactive(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	return ok && foreground(f)
}

// SharesTerminal reports whether a child must stay in our group: we are in a
// terminal's foreground, and in another group the child would be stopped for
// reading it, as a password prompt or pager does even when stdin is a pipe.
func SharesTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	return foreground(tty)
}

// HandsOffTerminal reports whether the child is to be given the terminal in a
// group of its own, so that its Ctrl+C stays with it and a signal that reaches
// us was sent to us. A piped stdout means another program in our group may be
// reading the terminal, so it is shared then.
func HandsOffTerminal(stdin io.Reader) bool {
	info, err := os.Stdout.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe == 0 && Interactive(stdin)
}

// setForeground gives the terminal to a group.
func setForeground(tty *os.File, pgrp int) {
	// Doing so from the background raises SIGTTOU unless ignored.
	signal.Ignore(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(int(tty.Fd()), unix.TIOCSPGRP, pgrp)
	signal.Reset(syscall.SIGTTOU)
}

// followStops does a shell's job control for a child that holds the terminal:
// when it is suspended we take the terminal back and suspend with it.
func (t *Tree) followStops(changed, resumed chan os.Signal) {
	defer t.jobs.Done()
	defer signal.Stop(changed)
	defer signal.Stop(resumed)
	for {
		select {
		case <-t.quit:
			return
		case <-changed:
		}
		pid := t.members.root.pid
		if p, err := readProcess(pid); err != nil || !p.stopped || p.identity != t.members.root.identity {
			continue
		}
		setForeground(t.tty, syscall.Getpgrp())
		select {
		case <-resumed:
		default:
		}
		_ = syscall.Kill(0, syscall.SIGTSTP)
		// The kernel discards SIGTSTP for a group no shell is watching, and
		// then nothing resumes us.
		select {
		case <-resumed:
		case <-time.After(200 * time.Millisecond):
		}
		// Resumed in the background, the child stops again when it reads.
		if foreground(t.tty) {
			setForeground(t.tty, pid)
		}
		_ = syscall.Kill(-pid, syscall.SIGCONT)
	}
}

// Close takes the terminal back. Call it once the command is over.
func (t *Tree) Close() {
	if t.tty == nil {
		return
	}
	close(t.quit)
	t.jobs.Wait()
	setForeground(t.tty, syscall.Getpgrp())
	t.tty = nil
}

// EndedByInterrupt reports whether SIGINT killed the command, which an exit
// status of 130 alone does not say.
func EndedByInterrupt(state *os.ProcessState) bool {
	ws, ok := state.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGINT
}

// guardEnv turns a second copy of this program into the guard of a tree.
const guardEnv = "ARBOVEIL_GUARD"

type guardSpec struct {
	PID            int
	Identity, Mark string
	Group          int
}

// The guard stops the tree if arboveil dies without saying it is done. A harness
// that SIGKILLs arboveil would otherwise leave whatever had left its group.
func init() {
	raw := os.Getenv(guardEnv)
	if raw == "" {
		return
	}
	if line, _ := bufio.NewReader(os.Stdin).ReadString('\n'); line == "" {
		var s guardSpec
		if json.Unmarshal([]byte(raw), &s) == nil {
			m := members{root: process{s.PID, s.Identity}, group: s.Group, mark: s.Mark}
			_ = m.stop()
		}
	}
	os.Exit(0)
}

// StartTree starts cmd. With ownGroup the child leads a new process group that
// can be signalled as one. Without it the child stays in the terminal's
// foreground group, so it can still read the terminal and be suspended.
func StartTree(cmd *exec.Cmd, ownGroup bool) (*Tree, error) {
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	adoptOrphans()
	mark := MarkPrefix + hex.EncodeToString(token[:]) + "=1"
	// An outer exec's mark stays, so its cancellation still reaches this tree.
	cmd.Env = append(cmd.Environ(), mark)
	if ownGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	var tty *os.File
	var changed, resumed chan os.Signal
	if ownGroup && HandsOffTerminal(cmd.Stdin) {
		tty = cmd.Stdin.(*os.File)
		cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, int(tty.Fd())
		// Listening before the child exists, so its first stop is not missed.
		changed, resumed = make(chan os.Signal, 1), make(chan os.Signal, 1)
		signal.Notify(changed, syscall.SIGCHLD)
		signal.Notify(resumed, syscall.SIGCONT)
	}
	if err := cmd.Start(); err != nil {
		if tty != nil {
			signal.Stop(changed)
			signal.Stop(resumed)
			// The child may have taken the terminal before failing to run.
			setForeground(tty, syscall.Getpgrp())
		}
		return nil, err
	}
	t := &Tree{ownGroup: ownGroup, members: members{parent: os.Getpid(), root: process{pid: cmd.Process.Pid}, mark: mark}}
	// Unreadable only once the command has ended.
	if p, err := readProcess(cmd.Process.Pid); err == nil {
		t.members.root.identity = p.identity
	}
	if ownGroup {
		t.members.group = cmd.Process.Pid
	}
	if tty != nil {
		t.tty, t.quit = tty, make(chan struct{})
		t.jobs.Add(1)
		go t.followStops(changed, resumed)
	}
	spec, err := json.Marshal(guardSpec{PID: t.members.root.pid, Identity: t.members.root.identity, Mark: mark, Group: t.members.group})
	if err == nil {
		guard := exec.Command(self)
		guard.Env = append(os.Environ(), guardEnv+"="+string(spec))
		guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if t.guardIn, err = guard.StdinPipe(); err == nil {
			if err = guard.Start(); err == nil {
				t.guard, t.members.guard = guard, guard.Process.Pid
			}
		}
	}
	if err != nil {
		_ = t.Kill()
		_ = cmd.Wait()
		t.Close()
		return nil, err
	}
	return t, nil
}

// Signal forwards sig to the child's group. In a shared terminal group the
// terminal delivers Ctrl+C itself, so only SIGTERM is passed to the child.
func (t *Tree) Signal(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	switch {
	case !ok:
	case t.ownGroup:
		_ = syscall.Kill(-t.members.root.pid, s)
	case s == syscall.SIGTERM:
		_ = syscall.Kill(t.members.root.pid, s)
	}
}

// Kill sends SIGTERM to the whole tree, then SIGKILL two seconds later.
func (t *Tree) Kill() error {
	err := t.members.stop()
	t.Release()
	return err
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

type procInfo struct {
	pid, ppid, pgid int
	identity        string
	stopped         bool
}

type process struct {
	pid      int
	identity string
}

func (p process) alive() bool {
	now, err := readProcess(p.pid)
	return err == nil && now.identity == p.identity
}

// members says what belongs to one tree. Processes are signalled one by one,
// each only while it is still the one that was found, never by a group number
// that could since have been given to a stranger.
type members struct {
	root   process
	group  int    // zero when the root shares our group, or once it is empty
	mark   string // environment entry everything in the tree inherits
	parent int    // whose children belong to the tree, when that is us
	guard  int
}

// independent reports a daemon arboveil itself started, which cancelling leaves
// running: our own program, leading its own session, with no tree's mark.
func independent(pid int, self os.FileInfo) bool {
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		return false
	}
	env := environment(pid)
	if len(env) == 0 || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, MarkPrefix) }) {
		return false
	}
	other, err := os.Stat(executable(pid))
	return err == nil && os.SameFile(self, other)
}

func (m *members) find() ([]process, error) {
	all, err := listProcesses()
	if err != nil {
		return nil, err
	}
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	self, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	children := map[int][]procInfo{}
	var queue []procInfo
	grouped := false
	for _, p := range all {
		children[p.ppid] = append(children[p.ppid], p)
		inGroup := m.group > 1 && p.pgid == m.group
		grouped = grouped || inGroup
		// The identity was read before the environment, so a number reused in
		// between fails the check made before signalling.
		if inGroup || p.pid == m.root.pid && p.identity == m.root.identity ||
			m.parent > 0 && p.ppid == m.parent || m.mark != "" && slices.Contains(environment(p.pid), m.mark) {
			queue = append(queue, p)
		}
	}
	if !grouped {
		m.group = 0
	}
	var found []process
	seen := map[int]bool{os.Getpid(): true, m.guard: true}
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		if p.pid <= 1 || seen[p.pid] {
			continue
		}
		seen[p.pid] = true
		// Not looked past: what a daemon runs is its own.
		if p.pid != m.root.pid && independent(p.pid, self) {
			continue
		}
		found = append(found, process{p.pid, p.identity})
		queue = append(queue, children[p.pid]...)
	}
	return found, nil
}

func (m *members) stop() error {
	var errs []error
	// Repeat: what is being stopped can still start processes.
	for range 5 {
		found, err := m.find()
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		if len(found) == 0 {
			return errors.Join(errs...)
		}
		errs = append(errs, stopProcesses(found))
	}
	return errors.Join(append(errs, errors.New("processes kept running"))...)
}

// waitEnded polls for at most limit while any of procs is alive.
func waitEnded(procs []process, limit time.Duration) {
	for deadline := time.Now().Add(limit); slices.ContainsFunc(procs, process.alive) && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
}

// stopProcesses checks each identity before each signal, as a number freed in
// the meantime may already belong to another process.
func stopProcesses(procs []process) error {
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
	waitEnded(procs, 2*time.Second)
	signalAll(syscall.SIGKILL)
	waitEnded(procs, time.Second)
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

// ReapOrphans terminates services that outlived their daemon, with everything
// they started. A PID can be reused, so one is touched only while it leads the
// group and has the identity recorded at launch. It returns those it could not
// inspect or stop, for a later try.
func ReapOrphans(orphans []Orphan) (failed []Orphan, err error) {
	var errs []error
	for _, o := range orphans {
		if o.PID <= 1 || o.PID == syscall.Getpgrp() || o.Identity == "" {
			continue
		}
		p, err := readProcess(o.PID)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			failed, errs = append(failed, o), append(errs, err)
		case p.pgid == o.PID && p.identity == o.Identity:
			m := members{root: process{o.PID, o.Identity}, group: o.PID}
			if err := m.stop(); err != nil {
				failed, errs = append(failed, o), append(errs, err)
			}
		}
	}
	return failed, errors.Join(errs...)
}
