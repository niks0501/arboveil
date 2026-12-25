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

// useMail keeps a worktree's listener up for a command until release runs. It
// fails when port, which the command's environment names, cannot be had.
func (d *Daemon) useMail(path string, port int) (release func(), ok bool) {
	path = gitwt.NormalizePath(path)
	s := d.session(path)
	s.Lock()
	defer s.Unlock()
	// The preview may have slept since the command was hydrated.
	if !d.sinkMgr.BindExact(path, port) {
		return nil, false
	}
	u := &execUse{path}
	d.execs.Store(u, true)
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
	}, true
}

// listenMail binds the worktree's sink again after an unbind. The lease's port
// is the one its env files name; a hydrate may have moved it since h was built,
// and another program may hold it by now. The caller holds the session.
func (d *Daemon) listenMail(s *session, h *Hydration) (*Hydration, error) {
	if h.SMTPPort == 0 {
		return h, nil
	}
	path := h.Worktree.WorktreePath
	rec, err := d.store.GetWorktree(path)
	if err != nil {
		return nil, err
	}
	// A lease without a port belongs to a newer config with the sink off; h's
	// running environment still needs its own.
	leased := 0
	if rec != nil {
		leased = rec.SMTPPort
	}
	want := h.SMTPPort
	if leased > 0 {
		want = leased
	}
	port, err := d.sinkMgr.BindSMTP(path, want)
	if err != nil {
		return nil, err
	}
	if port == h.SMTPPort && port == want {
		return h, nil
	}
	moved := *h
	moved.SMTPPort = port
	moved.MergedEnv = envfile.RepointMail(h.MergedEnv, h.SMTPPort, port)
	// The main checkout's files are never written.
	if !h.Worktree.IsMain && leased > 0 && leased != port {
		for _, rel := range h.Config.Env.Files {
			if err := envfile.RepointMailFile(h.Worktree.MainRepoPath, path, rel, leased, port); err != nil {
				return nil, err
			}
		}
	}
	if leased > 0 && leased != port {
		rec.SMTPPort = port
		if _, err := d.store.UpsertWorktree(context.Background(), *rec); err != nil {
			return nil, err
		}
	}
	s.forgetHydration()
	return &moved, nil
}
