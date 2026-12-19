package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type session struct {
	sync.Mutex
	preview *preview
	git     gitSnapshot
	running [32]byte
	cached  *Hydration
	inputs  map[string]stamp
}
type stamp struct{ Size, Modified int64 }

func (d *Daemon) session(key string) *session {
	v, _ := d.sessions.LoadOrStore(key, &session{})
	return v.(*session)
}

func stat(path string) (stamp, error) {
	fi, e := os.Stat(path)
	if os.IsNotExist(e) {
		return stamp{-1, 0}, nil
	}
	if e != nil {
		return stamp{}, e
	}
	return stamp{fi.Size(), fi.ModTime().UnixNano()}, nil
}

func (s *session) valid(req hydrateRequest) bool {
	h := s.cached
	if req.Fresh || req.Restart || h == nil {
		return false
	}
	if len(req.Config.Hooks.PostHydrate) > 0 && (req.TimeoutSec == 0 || s.running == [32]byte{}) {
		return false
	}
	if h.ConfigPath != req.Path || *h.Worktree != *req.Worktree || !reflect.DeepEqual(h.Config, req.Config) {
		return false
	}
	for p, old := range s.inputs {
		if cur, e := stat(p); e != nil || cur != old {
			return false
		}
	}
	return true
}

func (s *session) remember(h *Hydration) {
	cfg := h.Config
	wt := h.Worktree
	// External databases may be removed independently of local file stamps.
	if cfg.Database.Mode != "none" && cfg.Database.Mode != "sqlite-backup" {
		return
	}
	paths := []string{h.BrowserProfileDir, filepath.Join(wt.WorktreePath, ".arboveil", "deps-manifest.json")}
	paths = append(paths, h.StoragePath, h.Database.DBPath, h.Database.GoldenPath)
	for _, root := range []string{wt.MainRepoPath, wt.WorktreePath} {
		for _, f := range cfg.Env.Files {
			p := filepath.Join(root, f)
			paths = append(paths, p, p+".example", p+".template")
		}
		for _, f := range cfg.Deps.Lockfiles {
			paths = append(paths, filepath.Join(root, f))
		}
		for _, dep := range h.Deps.Paths {
			p := filepath.Join(root, dep.Path)
			paths = append(paths, p, dep.PoolPath)
			for _, name := range []string{"pnpm-lock.yaml", "bun.lock", "bun.lockb", "package-lock.json", "yarn.lock", "composer.lock", "uv.lock"} {
				paths = append(paths, filepath.Join(filepath.Dir(p), name))
			}
		}
	}
	for _, p := range h.Deps.MutableCaches {
		paths = append(paths, filepath.Join(wt.WorktreePath, p))
	}
	s.inputs = make(map[string]stamp)
	for _, p := range paths {
		if p == "" {
			continue
		}
		v, e := stat(p)
		if e != nil {
			return
		}
		s.inputs[p] = v
	}
	s.cached = h
}

type HydrateOptions struct {
	Fresh, Restart, Exec, Detach bool
	TimeoutSec                   int
}
type hydrateRequest struct {
	Worktree  *gitwt.Info
	Config    *config.Config
	Path      string
	CallerEnv []string
	HydrateOptions
}

func (d *Daemon) handleHydrate(w http.ResponseWriter, r *http.Request) {
	var req hydrateRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Worktree == nil || req.Config == nil {
		http.Error(w, "invalid hydration", 400)
		return
	}

	s := d.session(req.Worktree.WorktreePath)
	s.Lock()
	defer s.Unlock()
	start := time.Now()
	h := s.cached
	if !s.valid(req) {
		s.cached = nil
		var e error

		provCtx := r.Context()
		var cancel context.CancelFunc
		if req.Detach {
			provCtx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute+time.Duration(2*len(req.Config.Services)*req.TimeoutSec)*time.Second)
			defer cancel()
		}
		h, e = d.provision(provCtx, req.Worktree, req.Config, req.Path, req.Fresh, req.CallerEnv)

		if e != nil {
			d.failure(w, e)
			return
		}
		s.remember(h)
	}
	out := *h
	out.DurationMS = time.Since(start).Milliseconds()
	if req.TimeoutSec > 0 {
		var e error
		out.Services, out.Reused, e = d.start(r.Context(), s, h, req.HydrateOptions, false)
		if e != nil {
			d.failure(w, e)
			return
		}
	}
	if !req.Exec {
		out.MergedEnv = nil
		masked := *out.Database
		masked.EnvValue = d.masker.Scrub(masked.EnvValue)
		masked.DBName = d.masker.Scrub(masked.DBName)
		out.Database = &masked

		for i := range out.Services {
			out.Services[i].ReadyURL = d.masker.Scrub(out.Services[i].ReadyURL)
		}
	}
	writeJSON(w, 200, out)
}

func (d *Daemon) failure(w http.ResponseWriter, e error) {
	a := aperr.From(e)
	writeJSON(w, 500, map[string]any{"ok": false, "details": a.Details, "code": a.Code, "reason": d.masker.Scrub(a.Reason), "fix_command": d.masker.Scrub(a.FixCommand)})
}

// A refused connection is safe to replay; a lost response after provisioning is not.
func request(ctx context.Context, home string, port int, path string, payload, output any) error {
	if meta, e := ReadMeta(home); e == nil {
		c := &Client{meta: *meta, homeDir: home, http: &http.Client{}}
		e = c.doJSON(ctx, http.MethodPost, path, payload, output)
		var op *net.OpError
		if !errors.As(e, &op) || op.Op != "dial" {
			return e
		}
	}
	c, e := EnsureRunning(home, port)
	if e != nil {
		return e
	}
	return c.doJSON(ctx, http.MethodPost, path, payload, output)
}

func Hydrate(ctx context.Context, home string, wt *gitwt.Info, cfg *config.Config, path string, opts HydrateOptions) (*Hydration, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute+time.Duration(2*len(cfg.Services)*opts.TimeoutSec)*time.Second)
	defer cancel()
	var out Hydration
	req := hydrateRequest{Worktree: wt, Config: cfg, Path: path, HydrateOptions: opts}
	if len(cfg.Hooks.PostHydrate) > 0 || cfg.Database.MigrateCmd != "" || len(cfg.Deps.Paths) > 0 && cfg.Deps.Strategy != "none" {
		req.CallerEnv = os.Environ()
	}
	e := request(ctx, home, cfg.Proxy.Port, "/hydrate", req, &out)
	if e == nil && out.Worktree == nil {
		return nil, fmt.Errorf("invalid hydrate response")
	}
	return &out, e
}
