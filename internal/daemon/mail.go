package daemon

import (
	"context"

	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// execUse marks a command that arboveil exec is running in a worktree.
type execUse struct{ path string }

func (d *Daemon) execRunning(path string) bool {
	running := false
	d.execs.Range(func(k, _ any) bool {
		running = k.(*execUse).path == path
		return !running
	})
	return running
}

// unbindMail closes a sleeping worktree's listener unless a command there may
// still send mail. The caller holds the worktree's session.
func (d *Daemon) unbindMail(path string) {
	if !d.execRunning(path) {
		d.sinkMgr.UnbindSMTP(path)
	}
}

// useMail keeps a worktree's listener up for a command until release runs.
func (d *Daemon) useMail(path string) (release func()) {
	path = gitwt.NormalizePath(path)
	s := d.session(path)
	s.Lock()
	defer s.Unlock()
	u := &execUse{path}
	d.execs.Store(u, true)
	// The preview may have slept since the command was hydrated.
	d.sinkMgr.Rebind(path)
	return func() {
		d.execs.Delete(u)
		// Not on this goroutine: a hydration may hold the session for minutes.
		go func() {
			s.Lock()
			defer s.Unlock()
			if p := s.preview; p != nil && p.State() == "sleeping" {
				d.unbindMail(path)
			}
		}()
	}
}

// listenMail binds h's sink port again after an unbind. Another program may hold
// it by now, and then what named the old port moves to the new one. The caller
// holds the worktree's session.
func (d *Daemon) listenMail(s *session, h *Hydration) (*Hydration, error) {
	if h.SMTPPort == 0 {
		return h, nil
	}
	path := h.Worktree.WorktreePath
	port, err := d.sinkMgr.BindSMTP(path, h.SMTPPort)
	if err != nil || port == h.SMTPPort {
		return h, err
	}
	moved := *h
	moved.SMTPPort = port
	moved.MergedEnv = envfile.RepointMail(h.MergedEnv, h.SMTPPort, port)
	// The main checkout's files are never written.
	if !h.Worktree.IsMain {
		for _, rel := range h.Config.Env.Files {
			if err := envfile.RepointMailFile(path, rel, h.SMTPPort, port); err != nil {
				return nil, err
			}
		}
	}
	rec, err := d.store.GetWorktree(path)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		rec.SMTPPort = port
		if _, err := d.store.UpsertWorktree(context.Background(), *rec); err != nil {
			return nil, err
		}
	}
	s.forgetHydration()
	return &moved, nil
}
