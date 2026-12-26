//go:build !windows

package supervisor

import (
	"crypto/rand"
	"encoding/hex"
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
	members members
	// tty is set while the child's group is given the terminal.
	tty *os.File
	// holding is set while we have the child, not the shell or our group, given
	// the terminal. followTerminal owns it until Close has waited for it.
	holding bool
	// borrowed is set while another program of our group holds it instead.
	borrowed atomic.Bool
	// alone tells followTerminal that nothing else of our group is left to hold it.
	alone chan struct{}
	quit  chan struct{}
	jobs  sync.WaitGroup
}

// MarkPrefix starts the variable naming a command's tree. A process meant to
// outlive every command, as arboveil's daemon is, must not inherit one.
const MarkPrefix = "ARBOVEIL_EXEC_"

// DeclareIndependent does nothing here: cancelling spares a daemon for how it
// was launched, which independent reads from the process itself.
func DeclareIndependent() error { return nil }

// A shell without job control starts a background command with SIGINT ignored,
// in the script's own group, so it looks like the foreground. Read before any
// signal.Notify undoes it.
var ignoredAtStart = signal.Ignored(os.Interrupt)

func foreground(f *os.File) bool {
	// The ioctl only answers for our own controlling terminal.
	pgrp, err := unix.IoctlGetInt(int(f.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == syscall.Getpgrp()
}

// terminal returns our controlling terminal when we are its foreground, for a
// child that reads input to be given in a group of its own. Its Ctrl+C then
// stays with it, and a signal that reaches us was sent to us.
func terminal(stdin io.Reader) *os.File {
	if stdin == nil || ignoredAtStart {
		return nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	if !foreground(tty) {
		_ = tty.Close()
		return nil
	}
	return tty
}

func setForeground(tty *os.File, pgrp int) {
	// Doing so from the background raises SIGTTOU unless ignored.
	signal.Ignore(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(int(tty.Fd()), unix.TIOCSPGRP, pgrp)
	signal.Reset(syscall.SIGTTOU)
}

// followTerminal does a shell's job control for a child that holds the terminal:
// when it is suspended we take the terminal back and suspend with it. Another
// program of our group, as a pager down a pipe, is lent the terminal when it
// reaches for it, and the child gets it back when it does the same.
func (t *Tree) followTerminal(changed, resumed, wanted chan os.Signal) {
	defer t.jobs.Done()
	defer signal.Stop(changed)
	defer signal.Stop(resumed)
	defer signal.Stop(wanted)
	// setForeground resets SIGTTOU, which also ends our watching for it.
	give := func(group int) {
		setForeground(t.tty, group)
		t.holding = group != syscall.Getpgrp()
		signal.Notify(wanted, syscall.SIGTTIN, syscall.SIGTTOU)
	}
	for {
		select {
		case <-t.quit:
			return
		case <-t.alone:
			// With the other program gone, the child's keys and the signals sent
			// to us can be told apart again.
			if same, _ := t.members.root.check(); same && !t.holding && foreground(t.tty) && t.borrowed.Swap(false) {
				give(t.members.root.pid)
			}
			continue
		case <-wanted:
			if !t.holding && !foreground(t.tty) {
				// We are a background job: stop as one, leaving the shell its terminal.
				_ = syscall.Kill(0, syscall.SIGTSTP)
				continue
			}
			t.borrowed.Store(true)
			if t.holding {
				give(syscall.Getpgrp())
			}
			_ = syscall.Kill(0, syscall.SIGCONT)
			continue
		case <-changed:
		}
		pid := t.members.root.pid
		if p, err := readProcess(pid); err != nil || !p.stopped || p.identity != t.members.root.identity {
			continue
		}
		if !t.borrowed.Swap(false) {
			if t.holding {
				give(syscall.Getpgrp())
			}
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
		}
		// Resumed in the background, the child stops again when it reads.
		if foreground(t.tty) {
			give(pid)
		}
		if same, _ := t.members.root.check(); same {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
		}
	}
}

// HoldsTerminal reports whether the child was given the terminal.
func (t *Tree) HoldsTerminal() bool { return t.tty != nil }

// Typed reports whether the SIGINT just received is to be treated as typed: a
// signal does not say who sent it, and another program of our group holds the
// terminal. The child is then passed it as the terminal would have.
func (t *Tree) Typed() bool {
	if !t.borrowed.Load() {
		return false
	}
	t.Signal(os.Interrupt)
	if all, err := listProcesses(); err == nil && !slices.ContainsFunc(all, func(p procInfo) bool {
		return p.pgid == syscall.Getpgrp() && p.pid != os.Getpid()
	}) {
		select {
		case t.alone <- struct{}{}:
		default:
		}
	}
	return true
}

// Close takes the terminal back. Call it once the command is over.
func (t *Tree) Close() {
	if t.quit == nil {
		return
	}
	close(t.quit)
	t.jobs.Wait()
	t.quit = nil
	if t.tty != nil {
		// After bg the shell has it, and taking it would break its job control.
		if t.holding {
			setForeground(t.tty, syscall.Getpgrp())
		}
		_ = t.tty.Close()
	}
}

// EndedByInterrupt reports whether SIGINT killed the command, which an exit
// status of 130 alone does not say.
func EndedByInterrupt(state *os.ProcessState) bool {
	ws, ok := state.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGINT
}

// valid holds a mark to its full form, since a short one would match strangers.
func (o Owned) valid() bool {
	return (o.PID == 0 || o.PID > 1) && (o.Group == 0 || o.Group == o.PID) &&
		len(o.Mark) == len(MarkPrefix)+24+len("=1") && strings.HasPrefix(o.Mark, MarkPrefix) && strings.HasSuffix(o.Mark, "=1")
}

// Stop ends the tree o names, for whoever outlives the process that started it.
func (o Owned) Stop() error {
	if !o.valid() {
		return nil
	}
	m := members{root: process{o.PID, o.Identity}, group: o.Group, mark: o.Mark}
	return m.stop()
}

// listing and reading are listProcesses and readProcess, replaced by tests of
// ones that fail or lag behind.
var (
	listing = listProcesses
	reading = readProcess
	probing = func(group int) error { return syscall.Kill(-group, 0) }
)

// ErrStarted marks a failure that came after the command had begun to run.
var ErrStarted = errors.New("the command had started")

// StartTree starts cmd as the leader of a new process group, giving it the
// terminal when it reads input and we are in the foreground. guard is told what
// to stop should we die, before the command runs and again once it is running.
func StartTree(cmd *exec.Cmd, guard func(Owned) error) (*Tree, error) {
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	if err := adoptOrphans(); err != nil {
		return nil, fmt.Errorf("adopt orphaned processes: %w", err)
	}
	mark := MarkPrefix + hex.EncodeToString(token[:]) + "=1"
	// An outer exec's mark stays, so its cancellation still reaches this tree.
	cmd.Env = append(withoutDetached(cmd.Environ()), mark)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The mark alone finds the tree if we die while it is starting.
	if err := guard(Owned{Mark: mark}); err != nil {
		return nil, err
	}
	t := &Tree{members: members{parent: os.Getpid(), mark: mark}, quit: make(chan struct{})}
	// Listening before the child exists, so its first stop or exit is not missed.
	changed, resumed := make(chan os.Signal, 1), make(chan os.Signal, 1)
	wanted, exited := make(chan os.Signal, 1), make(chan os.Signal, 1)
	if t.tty = terminal(cmd.Stdin); t.tty != nil {
		cmd.SysProcAttr.Foreground, cmd.SysProcAttr.Ctty = true, int(t.tty.Fd())
		signal.Notify(changed, syscall.SIGCHLD)
		signal.Notify(resumed, syscall.SIGCONT)
		signal.Notify(wanted, syscall.SIGTTIN, syscall.SIGTTOU)
	}
	signal.Notify(exited, syscall.SIGCHLD)
	if err := cmd.Start(); err != nil {
		signal.Stop(changed)
		signal.Stop(resumed)
		signal.Stop(wanted)
		signal.Stop(exited)
		if t.tty != nil {
			// The child may have taken the terminal before failing to run.
			setForeground(t.tty, syscall.Getpgrp())
			_ = t.tty.Close()
		}
		return nil, err
	}
	t.members.root = process{pid: cmd.Process.Pid}
	// Left empty when it cannot be read: the group and the mark still find the tree.
	if p, err := readProcess(cmd.Process.Pid); err == nil {
		t.members.root.identity = p.identity
	}
	t.members.group = cmd.Process.Pid
	t.members.unreaped = true
	t.jobs.Add(1)
	go t.reap(exited)
	if t.tty != nil {
		t.holding = true
		t.alone = make(chan struct{}, 1)
		t.jobs.Add(1)
		go t.followTerminal(changed, resumed, wanted)
	}
	if err := guard(Owned{PID: t.members.root.pid, Identity: t.members.root.identity, Mark: mark, Group: t.members.group}); err != nil {
		stopped := t.Kill()
		waited := make(chan struct{})
		go func() { _ = t.Wait(cmd); close(waited) }()
		select {
		case <-waited:
		case <-time.After(3 * time.Second):
		}
		t.Close()
		return nil, fmt.Errorf("%w: arm the cleanup: %v", ErrStarted, errors.Join(err, stopped))
	}
	return t, nil
}

// Wait waits for the command, recording what it leaves in its group.
func (t *Tree) Wait(cmd *exec.Cmd) error {
	awaitExit(cmd.Process.Pid)
	t.members.mu.Lock()
	t.members.leaderEnded()
	t.members.mu.Unlock()
	return cmd.Wait()
}

// reap collects the adopted descendants that end while the command runs.
func (t *Tree) reap(exited chan os.Signal) {
	defer t.jobs.Done()
	defer signal.Stop(exited)
	for {
		select {
		case <-t.quit:
			return
		case <-exited:
			reapAdopted(t.members.root.pid)
		}
	}
}

// Signal forwards a signal that was sent to us to the child's group.
func (t *Tree) Signal(sig os.Signal) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return
	}
	// Found first: a worker is only traceable while its parents live.
	if all, err := listProcesses(); err == nil {
		_, _ = t.members.find(all)
	}
	t.members.mu.Lock()
	defer t.members.mu.Unlock()
	_, _ = t.members.send(s)
}

// Kill sends SIGTERM to the whole tree, then SIGKILL two seconds later.
func (t *Tree) Kill() error { return t.members.stop() }

// Release leaves what still runs alone: nothing here would stop it.
func (t *Tree) Release() error { return nil }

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
	mu     sync.Mutex
	root   process
	group  int    // zero once it is not ours
	mark   string // environment entry everything in the tree inherits
	parent int    // whose children belong to the tree, when that is us
	// known keeps what was found, for when the link that showed it is gone.
	known map[int]string
	// unreaped: the leader is yet to be waited for, so the number can be no
	// other group's and everyone in it is ours.
	unreaped bool
	// unlisted: the listing made as the leader ended failed, so who it left in
	// the group is not known.
	unlisted bool
}

// independent reports a daemon arboveil itself started, which cancelling leaves
// running: our own program, launched to run on its own, leading its own session,
// with no tree's mark.
func independent(pid int, images []os.FileInfo) bool {
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		return false
	}
	env := environment(pid)
	if !slices.Contains(env, DetachedEnv+"=1") || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, MarkPrefix) }) {
		return false
	}
	other, err := os.Stat(executable(pid))
	return err == nil && slices.ContainsFunc(images, func(image os.FileInfo) bool { return os.SameFile(image, other) })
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

// claim reports that the group is still the tree's. It forgets the group once
// nothing runs in it or its number is proven to be another's, and errs while
// what runs there cannot be shown to be either. It replaces all when that listing
// missed what shows the group is ours. The caller holds mu.
func (m *members) claim(all *[]procInfo) (bool, error) {
	// Whatever a listing shows: the leader may have forked and ended since.
	if m.unreaped {
		m.record(*all)
		return true, nil
	}
	if m.holds(*all) {
		return true, nil
	}
	// A process forked while a listing is read can be left out of it.
	var probe error
	grouped := m.group > 1
	if grouped {
		probe = probing(m.group)
		grouped = !errors.Is(probe, syscall.ESRCH)
	}
	if grouped {
		now, err := listing()
		if err != nil {
			return false, err
		}
		*all = now
		if m.holds(now) {
			return true, nil
		}
	}
	if err := m.unreadable(); err != nil {
		return false, err
	}
	// A number is not given out while a group has it, so another process with the
	// leader's shows the group we started to be gone.
	replaced := m.root.identity != "" && slices.ContainsFunc(*all, func(p procInfo) bool {
		return p.pid == m.group && p.identity != m.root.identity
	})
	if grouped && !replaced && (m.unlisted || hiddenMember(probe) || slices.ContainsFunc(*all, func(p procInfo) bool { return p.pgid == m.group })) {
		return false, fmt.Errorf("process group %d: what runs there is not shown to be what its command left, so it was not signalled", m.group)
	}
	m.group = 0
	return false, nil
}

// unreadable reports a known member that cannot be read, which is not thereby
// gone. Only known ones: others we may not read are not ours to report.
func (m *members) unreadable() error {
	check := func(pid int, identity string) error {
		if identity == "" {
			return nil
		}
		if _, err := reading(pid); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("process %d: %w", pid, err)
		}
		return nil
	}
	errs := []error{check(m.root.pid, m.root.identity)}
	for pid, identity := range m.known {
		if pid != m.root.pid {
			errs = append(errs, check(pid, identity))
		}
	}
	return errors.Join(errs...)
}

// leaderEnded records who is left in the group. It is called once the leader has
// ended and before it is reaped: later they may show nothing that makes them
// ours.
func (m *members) leaderEnded() {
	all, err := listing()
	if err == nil {
		m.record(all)
	}
	m.unreaped, m.unlisted = false, err != nil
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

// send signals the group by its number only while the leader is unreaped, or
// when a member found to be ours is read in it just before. The caller holds mu.
func (m *members) send(s syscall.Signal) (sent bool, err error) {
	if m.group <= 1 {
		return false, nil
	}
	// A member that cannot be read is not thereby gone.
	var unread error
	in := func(pid int, identity string) bool {
		p, err := reading(pid)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			unread = err
		}
		return err == nil && identity != "" && p.identity == identity && p.pgid == m.group
	}
	ours := m.unreaped || in(m.root.pid, m.root.identity)
	for pid, identity := range m.known {
		if ours {
			break
		}
		ours = in(pid, identity)
	}
	if !ours {
		return false, unread
	}
	if err := syscall.Kill(-m.group, s); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			err = nil
		}
		return false, err
	}
	return true, nil
}

// endUnreaped ends the groups whose leader is yet to be waited for, which needs
// no listing: such a number can be no other group's. The caller holds the lock
// that keeps each leader from being reaped. It reports whether it had one.
func endUnreaped(trees ...*members) bool {
	var groups []int
	for _, m := range trees {
		if m.unreaped && m.group > 1 {
			groups = append(groups, m.group)
		}
	}
	if len(groups) == 0 {
		return false
	}
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	// Nothing can be asked who is left, and an ended leader still counts.
	time.Sleep(2 * time.Second)
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGKILL)
	}
	return true
}

// endOwn is what is left to do for a tree that could not be inspected.
func (m *members) endOwn(cause error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !endUnreaped(m) {
		return cause
	}
	return fmt.Errorf("only the command's own process group could be ended: %w", cause)
}

// find picks the tree's members out of a list of all processes.
func (m *members) find(all []procInfo) ([]process, error) {
	images, err := ownImages()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	group := 0
	var lost error
	if m.group > 1 {
		var ours bool
		if ours, lost = m.claim(&all); ours {
			group = m.group
		}
	}
	children := map[int][]procInfo{}
	var queue []procInfo
	for _, p := range all {
		children[p.ppid] = append(children[p.ppid], p)
		if group > 1 && p.pgid == group || p.pid == m.root.pid && p.identity == m.root.identity ||
			m.parent > 0 && p.ppid == m.parent || m.known[p.pid] != "" && m.known[p.pid] == p.identity {
			queue = append(queue, p)
		}
	}
	var found []process
	seen := map[int]bool{os.Getpid(): true}
	walk := func() {
		for i := 0; i < len(queue); i++ {
			p := queue[i]
			if p.pid <= 1 || seen[p.pid] {
				continue
			}
			seen[p.pid] = true
			// Not looked past: what a daemon runs is its own.
			if p.pid != m.root.pid && independent(p.pid, images) {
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
	// What was found is stopped first; a later pass reports the rest.
	if len(found) > 0 {
		lost = nil
	} else if lost == nil {
		lost = m.unreadable()
	}
	return found, lost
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
		all, err := listing()
		if err != nil {
			for _, m := range trees {
				errs = append(errs, m.endOwn(err))
			}
			return append(left, trees...), errors.Join(errs...)
		}
		var found []process
		var busy []*members
		for _, m := range trees {
			of, err := m.find(all)
			switch {
			case err != nil:
				left, errs = append(left, m), append(errs, m.endOwn(err))
			case len(of) > 0:
				found, busy = append(found, of...), append(busy, m)
			}
		}
		if pass == 5 && len(busy) > 0 {
			return append(left, busy...), errors.Join(append(errs, errors.New("processes kept running"))...)
		}
		if trees = busy; len(busy) > 0 {
			errs = append(errs, stopProcesses(found, busy))
		}
	}
	return left, errors.Join(errs...)
}

// waitEnded polls for at most limit while any of procs is alive or anything
// still runs in groups.
func waitEnded(procs []process, groups []int, limit time.Duration) {
	running := func() bool {
		return slices.ContainsFunc(procs, process.alive) || slices.ContainsFunc(groups, groupRuns)
	}
	for deadline := time.Now().Add(limit); running() && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
}

// groupRuns reports a process still running in the group. The probe alone also
// counts one that has ended and awaits its parent. A failed listing is left for
// the next pass to report.
func groupRuns(group int) bool {
	if errors.Is(probing(group), syscall.ESRCH) {
		return false
	}
	all, err := listing()
	return err == nil && slices.ContainsFunc(all, func(p procInfo) bool { return p.pgid == group })
}

// findAll is the members of every tree now. What it cannot tell is left for the
// next pass to report.
func findAll(trees []*members) []process {
	all, err := listing()
	if err != nil {
		return nil
	}
	var found []process
	for _, m := range trees {
		of, _ := m.find(all)
		found = append(found, of...)
	}
	return found
}

// stopProcesses checks each identity before each signal, as a number freed in
// the meantime may already belong to another process. The members are found
// again while the resistant ones still live: what they started during the grace
// cannot be shown to be theirs once they are killed.
func stopProcesses(procs []process, trees []*members) error {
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
	waitEnded(procs, nil, 2*time.Second)
	procs = append(procs, findAll(trees)...)
	// A member can fork after that listing. Signalling the group reaches the
	// child, and must come first, while a member still shows the group is ours.
	var groups []int
	for _, m := range trees {
		m.mu.Lock()
		// Our own group would take us with it. A refusal is left to signalAll and
		// the next pass, which report whatever still runs.
		if m.group != syscall.Getpgrp() {
			if sent, _ := m.send(syscall.SIGKILL); sent {
				groups = append(groups, m.group)
			}
		}
		m.mu.Unlock()
	}
	signalAll(syscall.SIGKILL)
	waitEnded(procs, groups, time.Second)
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
		case err != nil && !errors.Is(err, os.ErrNotExist):
			failed, errs = append(failed, o), append(errs, err)
		// Without its leader nothing in the group is signalled, but one still
		// running there is reported and kept.
		case err != nil || p.pgid == o.PID && p.identity == o.Identity:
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
