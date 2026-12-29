package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
)

// A warm lease has a random physical name. Derive it from the recorded slug
// and original endpoint, never a caller-supplied name or editable worktree .env.
func (d *Daemon) restoreLease(o *db.Options, rec state.WorktreeRecord) error {
	src, e := d.store.Source(rec.WorktreePath)
	if e != nil {
		return e
	}
	if src.StandbySlug != "" {
		o.Slug = src.StandbySlug
	}
	endpoint, e := db.Endpoint(*o)
	if e != nil {
		return e
	}
	name, _, _ := db.ResolveTarget(*o)
	if name != rec.DBName || (src.Endpoint != "" && src.Endpoint != endpoint) {
		return aperr.New("LEASE_CHANGED", "cannot verify the original database lease", "restore the original database settings")
	}
	return nil
}

// ResetDatabase rebuilds a server database through the daemon, which holds the record of what arboveil
// created and which templates leases use.
func ResetDatabase(ctx context.Context, home string, wt *gitwt.Info, cfg *config.Config, cfgPath string) (*db.Result, error) {
	port, e := config.MachinePort(home, cfg.Proxy.Port)
	if e != nil {
		return nil, e
	}
	// Migrations can outlast the default request deadline.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var res db.Result
	e = request(ctx, home, port, "/db/reset", hydrateRequest{Worktree: wt, Config: cfg, Path: cfgPath, CallerEnv: os.Environ()}, &res)
	return &res, e
}

// leaseReset records the lease of a worktree reset before it was ever hydrated.
func (d *Daemon) leaseReset(ctx context.Context, o db.Options, wt *gitwt.Info, cfg *config.Config, cfgPath string) error {
	rec, err := d.register(ctx, wt, cfg, o.MainEnv)
	if err != nil {
		return err
	}
	endpoint, err := db.Endpoint(o)
	if err != nil {
		return err
	}
	rec.DBMode = cfg.Database.Mode
	rec.DBName, rec.DBPath, _ = db.ResolveTarget(o)
	rec.Source = &state.CleanupSource{Files: cfg.Env.Files, Key: cfg.Database.EnvKey, Endpoint: endpoint, ConfigPath: cfgPath, ExplicitDSN: cfg.Database.DSN != ""}
	_, err = d.store.UpsertWorktree(ctx, *rec)
	return err
}

func (d *Daemon) handleReset(w http.ResponseWriter, r *http.Request) {
	var req hydrateRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Worktree == nil || req.Config == nil || req.Config.Database.Mode == "sqlite-backup" || req.Config.Database.Mode == "none" || req.Worktree.IsMain || gitwt.PathEqual(req.Worktree.MainRepoPath, req.Worktree.WorktreePath) {
		http.Error(w, "expected an isolated checkout with a server database", 400)
		return
	}
	wt, cfg := req.Worktree, req.Config
	for _, pair := range req.CallerEnv {
		if k, v, ok := strings.Cut(pair, "="); ok {
			d.masker.AddEnv(k, v)
		}
	}
	s := d.session(wt.WorktreePath)
	s.Lock()
	defer s.Unlock()
	rec, e := d.store.GetWorktree(wt.WorktreePath)
	if e != nil {
		d.failure(w, e)
		return
	}
	mysql := cfg.Database.Mode == "mysql"
	// A PostgreSQL reset also serves a worktree that was never hydrated.
	leased := rec != nil && rec.DBName != ""
	if mysql && !leased || leased && (rec.Project != cfg.Project || rec.Slug != wt.Slug || config.DatabaseMode(rec.DBMode) != cfg.Database.Mode || !gitwt.PathEqual(rec.MainRepoPath, wt.MainRepoPath) || rec.Branch != "" && rec.Branch != wt.Branch) {
		d.failure(w, aperr.New("DB_RESET_NEEDS_HYDRATE", "hydrate this worktree before resetting its database", "arboveil hydrate --json"))
		return
	}
	o := db.Options{
		MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath,
		Project: cfg.Project, Slug: wt.Slug, Config: cfg.Database,
		MainEnv:     envfile.Load(wt.MainRepoPath, cfg.Env.Files, d.masker),
		WorktreeEnv: envfile.Load(wt.WorktreePath, cfg.Env.Files, d.masker),
		CallerEnv:   req.CallerEnv,
	}
	// A request without an environment must not be filled from the daemon's own.
	if o.CallerEnv == nil {
		o.CallerEnv = []string{}
	}
	if leased {
		if e = d.restoreLease(&o, *rec); e != nil {
			d.failure(w, e)
			return
		}
	}
	if e = d.own(&o, cfg.Env.Files, req.Path); e != nil {
		d.failure(w, e)
		return
	}
	// Settings that cannot be isolated refuse the reset before it leaves a lease.
	env, e := db.ResetEnv(o, cfg, wt.Slug, proxy.LoopbackWebhookURL(d.meta.ProxyPort, cfg.Project, wt.Slug), d.masker)
	if e != nil {
		d.failure(w, e)
		return
	}
	// A lease taken before the build is what tracks its leftovers and holds its template.
	if !leased {
		if e = d.leaseReset(r.Context(), o, wt, cfg, req.Path); e != nil {
			d.failure(w, e)
			return
		}
	}
	o.WorktreeEnv = env
	res, e := db.Provision(r.Context(), o, true)
	if e != nil {
		d.failure(w, e)
		return
	}
	writeJSON(w, 200, res)
}
