package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// The session serializes process changes. The smaller preview lock never spans
// startup, so callers can join a wake or cancel without blocking other requests.
type preview struct {
	mu                sync.Mutex
	d                 *Daemon
	session           *session
	h                 *Hydration
	opts              HydrateOptions
	idle              time.Duration
	timer             *time.Timer
	last              time.Time
	active            int
	sleeping, retired bool
	needsRecovery     bool
	flight            *wakeFlight
	// Test seams for failure injection; nil uses the daemon's supervisor and store.
	stopFn, deleteFn func(string) error
}
type wakeFlight struct {
	done chan struct{}
	err  error
}

// idleAfter is how long a preview may go unvisited; 0 keeps it always running,
// outside the active preview limit.
func idleAfter(cfg *config.Config) time.Duration {
	if cfg.IdleSleep == "" {
		return 15 * time.Minute
	}
	idle, _ := time.ParseDuration(cfg.IdleSleep)
	return idle
}

// trimPreviews sleeps idle previews other than current's, least recently used
// first, until the running ones fit the limit. A caller holding current's
// session passes starting: current counts before it runs, and the pass never
// waits for another session, since two holders waiting on each other deadlock.
func (d *Daemon) trimPreviews(current *session, starting bool) {
	type candidate struct {
		p    *preview
		last time.Time
	}
	running := 0
	if starting {
		running = 1
	}
	var idle []candidate
	d.live.Range(func(k, _ any) bool {
		p := k.(*preview)
		if starting && p.session == current {
			return true
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.retired && !p.sleeping {
			running++
			if p.active == 0 && p.session != current {
				idle = append(idle, candidate{p, p.last})
			}
		}
		return true
	})
	slices.SortFunc(idle, func(a, b candidate) int { return a.last.Compare(b.last) })
	for _, c := range idle {
		if running <= d.maxPreviews {
			break
		}
		if !starting {
			c.p.session.Lock()
		} else if !c.p.session.TryLock() {
			continue
		}
		if c.p.sleepNow(0) {
			running--
		}
		c.p.session.Unlock()
	}
	// Busy previews are never stopped; their last request retries. A starting
	// pass is not serialized, so it may raise the flag but never lower it.
	if over := running > d.maxPreviews; over || !starting {
		d.overLimit.Store(over)
	}
}

// settlePreviews applies the limit once current's preview is running, for starts
// that overlapped or found the others busy. The caller holds no session. One
// pass at a time, or two could each sleep the other's preview.
func (d *Daemon) settlePreviews(current *session) {
	if d.maxPreviews <= 0 {
		return
	}
	d.settling.Lock()
	defer d.settling.Unlock()
	d.trimPreviews(current, false)
}

func (d *Daemon) arm(s *session, h *Hydration, opts HydrateOptions) {
	idle := idleAfter(h.Config)
	if idle <= 0 || d.gitContext.Err() != nil {
		return
	}
	if s.preview == nil {
		// --restart applies to the explicit start, not to later visits.
		opts.Restart = false
		p := &preview{d: d, session: s, h: h, opts: opts, idle: idle}
		s.preview = p
		d.live.Store(p, true)
		d.previews.Add(1)
		d.proxySrv.SetActivity(h.Worktree.WorktreePath, p)
	}
	p := s.preview
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sleeping = false
	p.needsRecovery = false
	p.touch()
	if d.maxPreviews > 0 {
		go d.settlePreviews(s)
	}
}

func (d *Daemon) disarm(s *session) {
	p := s.preview
	if p == nil {
		return
	}
	s.preview = nil
	d.live.Delete(p)
	p.mu.Lock()
	p.retired = true
	if p.timer != nil {
		p.timer.Stop()
	}
	p.mu.Unlock()
	d.previews.Add(-1)
}

func (p *preview) touch() {
	p.last = time.Now()
	if p.retired || p.sleeping || p.active != 0 {
		return
	}
	if p.timer == nil {
		p.timer = time.AfterFunc(p.idle, p.sleep)
	} else {
		p.timer.Reset(p.idle)
	}
}

func (p *preview) sleep() {
	p.session.Lock()
	defer p.session.Unlock()
	p.sleepNow(p.idle)
}

// keepAwake holds the preview of the worktree at path, without waking it, until
// release runs.
func (d *Daemon) keepAwake(path string) (release func()) {
	s := d.session(gitwt.NormalizePath(path))
	s.Lock()
	s.execs.Add(1)
	s.Unlock()
	return func() {
		// The command's exit waits for its hold to end, and a start in progress
		// can keep the session busy.
		go func() {
			s.Lock()
			// The timer may have fired during the hold, so start the idle window
			// again before letting go.
			if p := s.preview; p != nil {
				p.mu.Lock()
				p.touch()
				p.mu.Unlock()
			}
			s.execs.Add(-1)
			s.Unlock()
			if d.overLimit.Load() {
				d.settlePreviews(s)
			}
		}()
	}
}

// sleepNow stops a preview that is idle and unvisited for quiet, and reports
// whether it sleeps now. The caller holds the preview's session.
func (p *preview) sleepNow(quiet time.Duration) bool {
	s := p.session
	p.mu.Lock()
	if p.retired || p.active != 0 || s.execs.Load() != 0 || p.sleeping || time.Since(p.last) < quiet {
		p.mu.Unlock()
		return false
	}
	// Held while stopping so a concurrent request waits for a wake instead of
	// reaching a half-stopped process group.
	p.sleeping = true
	p.mu.Unlock()
	key := p.h.Worktree.WorktreePath
	p.d.proxySrv.FreezeTraces(key)
	stop, del := p.d.supMgr.StopWorktree, p.d.store.DeleteServices
	if p.stopFn != nil {
		stop = p.stopFn
	}
	if p.deleteFn != nil {
		del = p.deleteFn
	}
	// A failed stop may leave live services. Keep the fingerprint so start
	// can reuse a complete stack, but not after a successful stop.
	err := stop(key)
	if err == nil {
		s.running = [32]byte{}
		err = del(key)
	}
	if err != nil {
		p.mu.Lock()
		p.sleeping = false
		p.needsRecovery = true
		p.touch()
		p.mu.Unlock()
		return false
	}
	p.d.unbindMail(key)
	return true
}

func (p *preview) State() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retired {
		return "stopped"
	}
	if p.flight != nil {
		return "waking"
	}
	if p.sleeping {
		return "sleeping"
	}
	return "running"
}

var errRetired = errors.New("preview no longer current")

func (p *preview) Acquire(ctx context.Context) (func(), error) {
	p.mu.Lock()
	if p.retired {
		p.mu.Unlock()
		return nil, errRetired
	}
	p.active++
	if (p.sleeping || p.needsRecovery) && p.flight == nil {
		p.flight = &wakeFlight{done: make(chan struct{})}
		go p.wake(p.flight)
	}
	f := p.flight
	p.mu.Unlock()
	if f != nil {
		select {
		case <-ctx.Done():
			p.release()
			return nil, ctx.Err()
		case <-f.done:
			if f.err != nil {
				p.release()
				return nil, f.err
			}
		}
	}
	return p.release, nil
}

func (p *preview) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active--
	p.touch()
	if p.active == 0 && p.d.overLimit.Load() {
		go p.d.settlePreviews(p.session)
	}
}

func (p *preview) wake(f *wakeFlight) {
	s := p.session
	// Deferred first, so it runs once the session is released.
	defer p.d.settlePreviews(s)
	s.Lock()
	defer s.Unlock()
	f.err = errRetired
	if s.preview == p && p.d.gitContext.Err() == nil {
		// A checkout may have switched branches while asleep. Never start the new
		// branch against the previous branch's isolated environment.
		wt, e := gitwt.Detect(p.h.Worktree.WorktreePath)
		if e == nil && *wt == *p.h.Worktree {
			var h *Hydration
			if f.err = p.d.checkShadow(p.d.gitContext, p.h); f.err == nil {
				h, f.err = p.d.listenMail(s, p.h)
			}
			if f.err == nil {
				p.h = h
				_, _, f.err = p.d.start(p.d.gitContext, s, p.h, p.opts, true)
			}
			if f.err != nil {
				p.d.unbindMail(wt.WorktreePath)
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flight = nil
	if f.err == nil {
		p.sleeping = false
		p.needsRecovery = false
		p.touch()
	}
	close(f.done)
}
