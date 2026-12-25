package cli

import (
	"context"
	"fmt"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func (r *Runner) cmdDB(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return aperr.New("DB_USAGE", "expected `arboveil db reset`", "arboveil db reset --json")
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	cfg, _, err := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
	if err != nil {
		return err
	}
	if cfg.Database.Mode == "none" {
		return aperr.New("DB_NOT_CONFIGURED", "database isolation is disabled (mode = \"none\")", "configure [database] in arboveil.toml")
	}
	var res *db.Result
	if cfg.Database.Mode == "mysql" {
		res, err = daemon.ResetMySQL(ctx, r.HomeDir, wt, cfg)
	} else {
		mainEnv := envfile.Load(wt.MainRepoPath, cfg.Env.Files, r.Masker)
		wtEnv := envfile.Load(wt.WorktreePath, cfg.Env.Files, r.Masker)
		res, err = db.Provision(ctx, db.Options{
			MainRepoRoot: wt.MainRepoPath,
			WorktreeRoot: wt.WorktreePath,
			Project:      cfg.Project,
			Slug:         wt.Slug,
			Config:       cfg.Database,
			MainEnv:      mainEnv,
			WorktreeEnv:  wtEnv,
		}, true)
	}
	if err != nil {
		return err
	}
	flush := r.flushWorktreeRedis(ctx, wt, cfg)
	if r.JSONOut {
		r.emitJSON(withRedisFlush(map[string]any{
			"ok":       true,
			"worktree": wt.Slug,
			"database": res,
		}, flush))
		return nil
	}
	fmt.Fprintf(r.Stdout, "Reset database %s (%s) in %dms\n", res.DBName, res.Mode, res.DurationMS)
	r.printRedisFlush(flush)
	return nil
}

// flushWorktreeRedis asks the daemon, which owns the leases, to empty this
// worktree's Redis database. The database reset has already succeeded.
func (r *Runner) flushWorktreeRedis(ctx context.Context, wt *gitwt.Info, cfg *config.Config) string {
	if wt.IsMain || !cfg.Guard.RedisIsolate || !envfile.ReadRedis(envfile.Load(wt.MainRepoPath, cfg.Env.Files, r.Masker)).Present {
		return ""
	}
	port, err := config.MachinePort(r.HomeDir, cfg.Proxy.Port)
	if err == nil {
		var status string
		if status, err = daemon.FlushRedis(ctx, r.HomeDir, port, wt.WorktreePath); err == nil {
			return status
		}
	}
	return "failed: " + r.Masker.Scrub(err.Error())
}
