package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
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
		return fmt.Errorf("cannot verify original MySQL lease; restore the original database settings")
	}
	return nil
}

func ResetMySQL(ctx context.Context, home string, wt *gitwt.Info, cfg *config.Config) (*db.Result, error) {
	port, e := config.MachinePort(home, cfg.Proxy.Port)
	if e != nil {
		return nil, e
	}
	var res db.Result
	e = request(ctx, home, port, "/db/reset", hydrateRequest{Worktree: wt, Config: cfg, CallerEnv: os.Environ()}, &res)
	return &res, e
}

func (d *Daemon) handleReset(w http.ResponseWriter, r *http.Request) {
	var req hydrateRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Worktree == nil || req.Config == nil || req.Config.Database.Mode != "mysql" || req.Worktree.IsMain || gitwt.PathEqual(req.Worktree.MainRepoPath, req.Worktree.WorktreePath) {
		http.Error(w, "expected isolated MySQL checkout", 400)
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
	if rec == nil || rec.DBName == "" || rec.Project != cfg.Project || rec.Slug != wt.Slug || config.DatabaseMode(rec.DBMode) != "mysql" || !gitwt.PathEqual(rec.MainRepoPath, wt.MainRepoPath) {
		d.failure(w, fmt.Errorf("hydrate this worktree before resetting MySQL"))
		return
	}
	o := db.Options{
		MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath,
		Project: cfg.Project, Slug: wt.Slug, Config: cfg.Database,
		MainEnv:     envfile.Load(wt.MainRepoPath, cfg.Env.Files, d.masker),
		WorktreeEnv: envfile.Load(wt.WorktreePath, cfg.Env.Files, d.masker),
		CallerEnv:   req.CallerEnv,
	}
	if e = d.restoreLease(&o, *rec); e != nil {
		d.failure(w, e)
		return
	}
	res, e := db.Provision(r.Context(), o, true)
	if e != nil {
		d.failure(w, e)
		return
	}
	writeJSON(w, 200, res)
}
