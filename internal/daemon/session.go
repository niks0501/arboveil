package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/niks0501/arboveil/internal/envfile"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type session struct {
	sync.Mutex
	preview *preview
	// execs counts the running exec commands that keep this worktree's preview
	// awake, over any preview armed meanwhile. It rises under the session lock,
	// so it waits out a sleep in progress; the limit reads it without the lock.
	execs   atomic.Int64
	git     gitSnapshot
	running [32]byte
	cached  *Hydration
	// callerDB digests the caller variables the cached MergedEnv was isolated from.
	callerDB [32]byte
	inputs   map[string]stamp
	content  *fileinput.Snapshot
	done     *completion
}
type stamp struct{ Size, Modified int64 }

func (s *session) forgetHydration() { s.cached, s.inputs, s.content, s.done = nil, nil, nil, nil }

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
	if callerDatabaseEnv(req) != s.callerDB {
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
	return s.content.Matches()
}

func callerDatabaseEnv(req hydrateRequest) [32]byte {
	env := environment(req.CallerEnv)
	var b strings.Builder
	for _, key := range append(slices.Clone(envfile.DatabaseKeys), req.Config.Database.EnvKey, "DB_DATABASE") {
		v, ok := env[key]
		fmt.Fprintf(&b, "%q %t %q\n", key, ok, v)
	}
	return sha256.Sum256([]byte(b.String()))
}

func watchInputs(wt *gitwt.Info, cfg *config.Config) *fileinput.Snapshot {
	inputs := &fileinput.Snapshot{}
	inputs.Watch(filepath.Join(wt.WorktreePath, ".arboveil", "deps-manifest.json"))
	for _, root := range []string{wt.MainRepoPath, wt.WorktreePath} {
		for _, f := range cfg.Env.Files {
			p := filepath.Join(root, f)
			inputs.Watch(p)
			inputs.Watch(p + ".example")
			inputs.Watch(p + ".template")
		}
		// The first Compose file gives the worktree its own project name, so absent ones are watched too.
		for _, name := range config.ComposeFileNames {
			inputs.Watch(filepath.Join(root, name))
		}
		for _, f := range cfg.Deps.Lockfiles {
			inputs.Watch(filepath.Join(root, f))
		}
		if cfg.Deps.Strategy != "none" {
			for _, dep := range cfg.Deps.Paths {
				dir := filepath.Dir(filepath.Join(root, dep))
				for _, name := range []string{"pnpm-lock.yaml", "bun.lock", "bun.lockb", "package-lock.json", "yarn.lock", "composer.lock", "uv.lock"} {
					inputs.Watch(filepath.Join(dir, name))
				}
			}
		}
	}
	return inputs
}

func (s *session) remember(h *Hydration, content *fileinput.Snapshot) {
	wt := h.Worktree
	if mode := h.Config.Database.Mode; mode != "none" && mode != "sqlite-backup" {
		return
	}
	paths := []string{h.BrowserProfileDir, h.StoragePath, h.Database.DBPath, h.Database.GoldenPath}
	for _, dep := range h.Deps.Paths {
		paths = append(paths, filepath.Join(wt.MainRepoPath, dep.Path), filepath.Join(wt.WorktreePath, dep.Path), dep.PoolPath)
	}
	for _, p := range h.Deps.MutableCaches {
		paths = append(paths, filepath.Join(wt.WorktreePath, p))
	}
	metadata := make(map[string]stamp)
	for _, p := range paths {
		if p == "" || content.Has(p) {
			continue
		}
		p = filepath.Clean(p)
		if _, ok := metadata[p]; ok {
			continue
		}
		v, e := stat(p)
		if e != nil {
			return
		}
		metadata[p] = v
	}
	if content.Matches() {
		s.inputs, s.content, s.cached = metadata, content, h
	}
}

type HydrateOptions struct {
	Fresh, Restart, Exec, Detach bool
	TimeoutSec                   int
	// NoHydrate reuses an earlier hydration and fails with NOT_HYDRATED without one.
	NoHydrate bool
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

	// A request without an environment must not be filled from the daemon's own.
	if req.CallerEnv == nil {
		req.CallerEnv = []string{}
	}
	s := d.session(req.Worktree.WorktreePath)
	s.Lock()
	defer s.Unlock()
	start := time.Now()
	// A recreated checkout or database is set up again, however alike the rest is.
	if s.done != nil && !s.done.current(req.Worktree) {
		s.forgetHydration()
	}
	h := s.cached
	// A reused setup skips provisioning, but the shared stack may have stopped since.
	var shared []SharedStatus
	if len(req.Config.SharedServices) > 0 && s.valid(req) {
		var e error
		mainEnv := envfile.Load(req.Worktree.MainRepoPath, req.Config.Env.Files, d.masker)
		if shared, e = d.ensureShared(r.Context(), req.Worktree, req.Config, req.CallerEnv, mainEnv); e != nil {
			d.failure(w, e)
			return
		}
	}
	// A shadow replaced since setup sends the request through hydration again, which refuses it.
	if !s.valid(req) || d.checkShadow(r.Context(), h) != nil {
		s.forgetHydration()
		var e error

		provCtx := r.Context()
		var cancel context.CancelFunc
		if req.Detach {
			provCtx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute+time.Duration(2*len(req.Config.Services)*req.TimeoutSec)*time.Second)
			defer cancel()
		}
		inputs := watchInputs(req.Worktree, req.Config)
		h, e = d.provisionTracked(provCtx, req.Worktree, req.Config, req.Path, req.Fresh, req.CallerEnv, inputs)

		if e != nil {
			d.failure(w, e)
			return
		}
		if s.done, e = d.complete(h, inputs); e != nil {
			d.failure(w, e)
			return
		}
		s.remember(h, inputs)
		s.callerDB = callerDatabaseEnv(req)
	}
	h, e := d.listenMail(s, h)
	if e != nil {
		d.failure(w, e)
		return
	}
	out := *h
	if shared != nil {
		out.SharedServices = shared
	}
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
	// A dead older daemon leaves its file behind, so only a current one is dialed unchecked.
	if meta, e := ReadMeta(home); e == nil && meta.Protocol >= isolationProtocol {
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
	if cfg.Database.Mode != "none" || !opts.NoHydrate && (cfg.HasSharedStartCmd() || len(cfg.Hooks.PostHydrate) > 0 || len(cfg.Deps.Paths) > 0 && cfg.Deps.Strategy != "none") {
		req.CallerEnv = os.Environ()
	}
	if opts.NoHydrate {
		return reuse(ctx, home, req)
	}
	e := request(ctx, home, cfg.Proxy.Port, "/hydrate", req, &out)
	if e == nil && out.Worktree == nil {
		return nil, fmt.Errorf("invalid hydrate response")
	}
	return &out, e
}

// reuse asks the running daemon for an earlier hydration. It starts none, which
// would have nothing to reuse, and whatever keeps that hydration from being
// confirmed is NOT_HYDRATED, never a failure a harness may fall back from.
func reuse(ctx context.Context, home string, req hydrateRequest) (*Hydration, error) {
	var out Hydration
	meta, e := ReadMeta(home)
	if e == nil {
		c := &Client{meta: *meta, homeDir: home, http: &http.Client{}}
		e = c.doJSON(ctx, http.MethodPost, "/hydrate/env", req, &out)
	}
	if e == nil && out.Worktree == nil {
		e = errors.New("invalid hydrate response")
	}
	if e == nil {
		return &out, nil
	}
	// A refusal that forbids falling back names its own remedy; anything else only leaves the hydration unconfirmed.
	if a := aperr.From(e); !aperr.Classify(a.Code).FallbackSafe {
		return nil, a
	}
	return nil, aperr.New("NOT_HYDRATED", "no earlier hydration could be confirmed: "+e.Error(), "arboveil hydrate --json")
}
