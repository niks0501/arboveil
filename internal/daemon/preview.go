package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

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

func (d *Daemon) arm(s *session, h *Hydration, opts HydrateOptions) {
	idle, _ := time.ParseDuration(h.Config.IdleSleep)
	if h.Config.IdleSleep == "" {
		idle = 15 * time.Minute
	}
	if idle <= 0 || d.gitContext.Err() != nil {
		return
	}
	if s.preview == nil {
		// --restart applies to the explicit start, not to later visits.
		opts.Restart = false
		p := &preview{d: d, session: s, h: h, opts: opts, idle: idle}
		s.preview = p
		d.previews.Add(1)
		d.proxySrv.SetActivity(h.Worktree.WorktreePath, p)
	}
	p := s.preview
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sleeping = false
	p.needsRecovery = false
	p.touch()
}

func (d *Daemon) disarm(s *session) {
	p := s.preview
	if p == nil {
		return
	}
	s.preview = nil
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
	s := p.session
	s.Lock()
	defer s.Unlock()
	p.mu.Lock()
	if p.retired || p.active != 0 || p.sleeping || time.Since(p.last) < p.idle {
		p.mu.Unlock()
		return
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
	}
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
}

func (p *preview) wake(f *wakeFlight) {
	s := p.session
	s.Lock()
	defer s.Unlock()
	f.err = errRetired
	if s.preview == p && p.d.gitContext.Err() == nil {
		// A checkout may have switched branches while asleep. Never start the new
		// branch against the previous branch's isolated environment.
		wt, e := gitwt.Detect(p.h.Worktree.WorktreePath)
		if e == nil && *wt == *p.h.Worktree {
			if f.err = p.d.checkShadow(p.d.gitContext, p.h); f.err == nil {
				_, _, f.err = p.d.start(p.d.gitContext, s, p.h, p.opts, true)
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
