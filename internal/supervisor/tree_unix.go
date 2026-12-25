//go:build !windows

package supervisor

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	// sentinel stands beside us in a terminal group the child shares.
	sentinel *sentinel
	// tty is set while the child's group is given the terminal.
	tty  *os.File
	quit chan struct{}
	jobs sync.WaitGroup
}

// MarkPrefix starts the variable naming a command's tree. A process meant to
// outlive every command, as arboveil's daemon is, must not inherit one.
const MarkPrefix = "ARBOVEIL_EXEC_"

// DeclareIndependent does nothing here: cancelling spares a daemon for how it
// was launched, which independent reads from the process itself.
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
		if same, _ := t.members.root.check(); same {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
		}
	}
}

// Close takes the terminal back. Call it once the command is over.
func (t *Tree) Close() {
	if t.quit == nil {
		return
	}
	close(t.quit)
	t.jobs.Wait()
	t.quit = nil
	t.sentinel.stop()
	if t.tty != nil {
		setForeground(t.tty, syscall.Getpgrp())
		t.tty = nil
	}
}

// sentinel is an idle program in our process group. What is typed at the
// terminal reaches the whole group, so it dies of a typed Ctrl+C and outlives a
// SIGINT sent to us alone. It ends when our end of its input closes.
type sentinel struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	done chan struct{}
}

func startSentinel() (*sentinel, error) {
	cmd := exec.Command("cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &sentinel{cmd: cmd, in: in, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(s.done) }()
	return s, nil
}

func (s *sentinel) stop() {
	if s != nil {
		_ = s.in.Close()
		<-s.done
	}
}

func (s *sentinel) pid() int {
	if s == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Typed reports whether the SIGINT just received was typed at the terminal the
// child shares with us, and so has reached the child already.
func (t *Tree) Typed() bool {
	s := t.sentinel
	if s == nil {
		return false
	}
	select {
	case <-s.done:
	case <-time.After(500 * time.Millisecond):
		return false
	}
	typed := EndedByInterrupt(s.cmd.ProcessState)
	// Without a new one, the next SIGINT is taken as sent to us.
	t.sentinel, _ = startSentinel()
	t.members.sentinel.Store(int64(t.sentinel.pid()))
	return typed
}

// EndedByInterrupt reports whether SIGINT killed the command, which an exit
// status of 130 alone does not say.
func EndedByInterrupt(state *os.ProcessState) bool {
	ws, ok := state.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGINT
}

// guardArg, as the only argument, turns a second copy of this program into the
// guard of a tree. What to guard comes down a pipe from the first copy, never
// from the environment, which anyone could have set.
const guardArg = "__arboveil_guard"

type guardSpec struct {
	PID            int
	Identity, Mark string
	Group          int
}

func (s guardSpec) valid() bool {
	return s.PID > 1 && (s.Group == 0 || s.Group == s.PID) && strings.HasPrefix(s.Mark, MarkPrefix)
}

// The guard stops the tree if arboveil dies without saying it is done. A harness
// that SIGKILLs arboveil would otherwise leave whatever had left its group.
func init() {
	if len(os.Args) != 2 || os.Args[1] != guardArg {
		return
	}
	in := bufio.NewReader(os.Stdin)
	line, _ := in.ReadString('\n')
	var s guardSpec
	if json.Unmarshal([]byte(line), &s) == nil && s.valid() {
		if done, _ := in.ReadString('\n'); done == "" {
			m := members{root: process{s.PID, s.Identity}, group: s.Group, mark: s.Mark}
			_ = m.stop()
		}
	}
	os.Exit(0)
}

// ErrStarted marks a failure that came after the command had begun to run.
var ErrStarted = errors.New("the command had started")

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
	if err := adoptOrphans(); err != nil {
		return nil, fmt.Errorf("adopt orphaned processes: %w", err)
	}
	mark := MarkPrefix + hex.EncodeToString(token[:]) + "=1"
	// An outer exec's mark stays, so its cancellation still reaches this tree.
	cmd.Env = append(withoutDetached(cmd.Environ()), mark)
	if ownGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	t := &Tree{ownGroup: ownGroup, members: members{parent: os.Getpid(), mark: mark}, quit: make(chan struct{})}
	// Started before the command, so that failing to start it runs nothing.
	guard := exec.Command(self, guardArg)
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if t.guardIn, err = guard.StdinPipe(); err != nil {
		return nil, err
	}
	if err := guard.Start(); err != nil {
		return nil, fmt.Errorf("start the cleanup guard: %w", err)
	}
	t.guard, t.members.guard = guard, guard.Process.Pid
	if !ownGroup {
		if t.sentinel, err = startSentinel(); err != nil {
			_ = t.Release()
			return nil, fmt.Errorf("watch the terminal: %w", err)
		}
		t.members.sentinel.Store(int64(t.sentinel.pid()))
	}
	// Listening before the child exists, so its first stop or exit is not missed.
	changed, resumed, exited := make(chan os.Signal, 1), make(chan os.Signal, 1), make(chan os.Signal, 1)
	var tty *os.File
	if ownGroup && HandsOffTerminal(cmd.Stdin) {
		tty = cmd.Stdin.(*os.File)
		cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, int(tty.Fd())
		signal.Notify(changed, syscall.SIGCHLD)
		signal.Notify(resumed, syscall.SIGCONT)
	}
	signal.Notify(exited, syscall.SIGCHLD)
	if err := cmd.Start(); err != nil {
		signal.Stop(changed)
		signal.Stop(resumed)
		signal.Stop(exited)
		if tty != nil {
			// The child may have taken the terminal before failing to run.
			setForeground(tty, syscall.Getpgrp())
		}
		t.sentinel.stop()
		_ = t.Release()
		return nil, err
	}
	t.members.root = process{pid: cmd.Process.Pid}
	// Left empty when it cannot be read: the group and the mark still find the tree.
	if p, err := readProcess(cmd.Process.Pid); err == nil {
		t.members.root.identity = p.identity
	}
	if ownGroup {
		t.members.group = cmd.Process.Pid
	}
	t.jobs.Add(1)
	go t.reap(exited)
	if tty != nil {
		t.tty = tty
		t.jobs.Add(1)
		go t.followStops(changed, resumed)
	}
	spec, err := json.Marshal(guardSpec{PID: t.members.root.pid, Identity: t.members.root.identity, Mark: mark, Group: t.members.group})
	if err == nil {
		_, err = t.guardIn.Write(append(spec, '\n'))
	}
	if err != nil {
		_ = t.Kill()
		waited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(3 * time.Second):
		}
		t.Close()
		return nil, fmt.Errorf("%w: arm the cleanup guard: %v", ErrStarted, err)
	}
	return t, nil
}

// reap collects the adopted descendants that end while the command runs.
func (t *Tree) reap(exited chan os.Signal) {
	defer t.jobs.Done()
	defer signal.Stop(exited)
	root, guard := t.members.root.pid, t.members.guard
	ended := false
	for {
		select {
		case <-t.quit:
			return
		case <-exited:
			if !ended {
				if same, err := t.members.root.check(); !same && err == nil {
					ended = true
					t.members.rootEnded()
				}
			}
			reapAdopted(root, guard, int(t.members.sentinel.Load()))
		}
	}
}

// Signal forwards a signal that was sent to us: to the child's group, or to the
// child alone when it shares ours.
func (t *Tree) Signal(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	// Found first: a worker is only traceable while its parents live.
	all, err := listProcesses()
	if err != nil {
		return
	}
	_, _ = t.members.find(all)
	if t.ownGroup {
		// find leaves the group set only while it is still the command's.
		if group := t.members.current(); group > 1 {
			_ = syscall.Kill(-group, s)
		}
	} else if same, _ := t.members.root.check(); same {
		_ = syscall.Kill(t.members.root.pid, s)
	}
}

// Kill sends SIGTERM to the whole tree, then SIGKILL two seconds later.
func (t *Tree) Kill() error {
	err := t.members.stop()
	return errors.Join(err, t.Release())
}

// Release stands the guard down, leaving whatever still runs alone.
func (t *Tree) Release() error {
	if t.guard == nil {
		return nil
	}
	_, _ = io.WriteString(t.guardIn, "done\n")
	_ = t.guardIn.Close()
	_ = t.guard.Wait()
	t.guard = nil
	return nil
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

// check reports whether the process is still the one that was found. An error
// means that could not be told: it may be running, and must not be signalled.
func (p process) check() (bool, error) {
	now, err := readProcess(p.pid)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return now.identity == p.identity, nil
}

func (p process) alive() bool {
	same, err := p.check()
	return same || err != nil
}

// ProcessIdentity tells pid apart from a later process with the same number. It
// is empty when there is no such process to inspect.
func ProcessIdentity(pid int) string {
	p, err := readProcess(pid)
	if err != nil {
		return ""
	}
	return p.identity
}

// members says what belongs to one tree. Processes are signalled one by one,
// each only while it is still the one that was found, and by group number only
// while holds says the group is still the tree's.
type members struct {
	// mu guards group and known once the command runs.
	mu       sync.Mutex
	root     process
	group    int    // zero when the root shares our group, or once it is not ours
	mark     string // environment entry everything in the tree inherits
	parent   int    // whose children belong to the tree, when that is us
	guard    int
	sentinel atomic.Int64
	// known keeps what was found, for when the link that showed it is gone.
	known map[int]string
}

// independent reports a daemon arboveil itself started, which cancelling leaves
// running: our own program, launched to run on its own, leading its own session,
// with no tree's mark.
func independent(pid int, self os.FileInfo) bool {
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		return false
	}
	env := environment(pid)
	if !slices.Contains(env, DetachedEnv+"=1") || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, MarkPrefix) }) {
		return false
	}
	other, err := os.Stat(executable(pid))
	return err == nil && os.SameFile(self, other)
}

func (m *members) current() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.group
}

// holds reports that a process shown to be ours is in the group now: its
// leader, one found in it before, or one carrying the tree's mark. Without one
// the number may have been given to a stranger's group.
func (m *members) holds(all []procInfo) bool {
	in := func(p procInfo) bool { return p.pgid == m.group }
	return slices.ContainsFunc(all, func(p procInfo) bool {
		return in(p) && (p.pid == m.root.pid && p.identity == m.root.identity || m.known[p.pid] == p.identity)
	}) || m.mark != "" && slices.ContainsFunc(all, func(p procInfo) bool {
		return in(p) && slices.Contains(environment(p.pid), m.mark)
	})
}

// record remembers who is in the group.
func (m *members) record(all []procInfo) {
	if m.known == nil {
		m.known = map[int]string{}
	}
	for _, p := range all {
		if m.group > 1 && p.pgid == m.group {
			m.known[p.pid] = p.identity
		}
	}
}

// rootEnded records the group as the command ends, while its number cannot yet
// have gone to another: later those left may show nothing that makes them ours.
func (m *members) rootEnded() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if all, err := listProcesses(); err == nil {
		m.record(all)
	}
}

// find picks the tree's members out of a list of all processes.
func (m *members) find(all []procInfo) ([]process, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	self, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.group > 1 && !m.holds(all) {
		m.group = 0
	}
	children := map[int][]procInfo{}
	var queue []procInfo
	for _, p := range all {
		children[p.ppid] = append(children[p.ppid], p)
		if m.group > 1 && p.pgid == m.group || p.pid == m.root.pid && p.identity == m.root.identity ||
			m.parent > 0 && p.ppid == m.parent || m.known[p.pid] != "" && m.known[p.pid] == p.identity {
			queue = append(queue, p)
		}
	}
	var found []process
	seen := map[int]bool{os.Getpid(): true, m.guard: true, int(m.sentinel.Load()): true}
	walk := func() {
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
		queue = queue[:0]
	}
	walk()
	// Environments are read only for what ancestry has not already claimed. An
	// identity was read before its environment, so a number reused in between
	// fails the check made before signalling.
	if m.mark != "" {
		for _, p := range all {
			if !seen[p.pid] && slices.Contains(environment(p.pid), m.mark) {
				queue = append(queue, p)
			}
		}
		walk()
	}
	if m.known == nil {
		m.known = map[int]string{}
	}
	for _, p := range found {
		m.known[p.pid] = p.identity
	}
	return found, nil
}

func (m *members) stop() error {
	_, err := stopTrees([]*members{m})
	return err
}

// stopTrees ends the members of every tree under one grace period, and returns
// the trees that could not be inspected or emptied.
func stopTrees(trees []*members) (left []*members, err error) {
	var errs []error
	// Repeat: what is being stopped can still start processes.
	for pass := 0; len(trees) > 0; pass++ {
		all, err := listProcesses()
		if err != nil {
			return append(left, trees...), errors.Join(append(errs, err)...)
		}
		var found []process
		var busy []*members
		for _, m := range trees {
			of, err := m.find(all)
			switch {
			case err != nil:
				left, errs = append(left, m), append(errs, err)
			case len(of) > 0:
				found, busy = append(found, of...), append(busy, m)
			}
		}
		if pass == 5 && len(busy) > 0 {
			return append(left, busy...), errors.Join(append(errs, errors.New("processes kept running"))...)
		}
		if trees = busy; len(busy) > 0 {
			errs = append(errs, stopProcesses(found))
		}
	}
	return left, errors.Join(errs...)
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
			same, err := p.check()
			if err != nil {
				errs = append(errs, err)
			}
			if !same {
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
	var trees []*members
	queued := map[*members]Orphan{}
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
			m := &members{root: process{o.PID, o.Identity}, group: o.PID}
			trees, queued[m] = append(trees, m), o
		}
	}
	left, err := stopTrees(trees)
	for _, m := range left {
		failed = append(failed, queued[m])
	}
	return failed, errors.Join(append(errs, err)...)
}
