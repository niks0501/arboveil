package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
)

func (r *Runner) cmdDB(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return aperr.New("DB_USAGE", "expected `arboveil db reset`", "arboveil db reset --json")
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	cfg, cfgPath, err := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
	if err != nil {
		return err
	}
	if cfg.Database.Mode == "none" {
		return aperr.New("DB_NOT_CONFIGURED", "database isolation is disabled (mode = \"none\")", "configure [database] in arboveil.toml")
	}
	flushRedis, err := r.redisFlusher(ctx, wt, cfg)
	if err != nil {
		return err
	}
	var res *db.Result
	if cfg.Database.Mode != "sqlite-backup" {
		res, err = daemon.ResetDatabase(ctx, r.HomeDir, wt, cfg, cfgPath)
	} else {
		mainEnv := envfile.Load(wt.MainRepoPath, cfg.Env.Files, r.Masker)
		wtEnv := envfile.Load(wt.WorktreePath, cfg.Env.Files, r.Masker)
		opts := db.Options{
			MainRepoRoot: wt.MainRepoPath,
			WorktreeRoot: wt.WorktreePath,
			Project:      cfg.Project,
			Slug:         wt.Slug,
			Config:       cfg.Database,
			MainEnv:      mainEnv,
			WorktreeEnv:  wtEnv,
		}
		if !wt.IsMain {
			port, err := config.MachinePort(r.HomeDir, cfg.Proxy.Port)
			if err != nil {
				return err
			}
			if opts.WorktreeEnv, err = db.ResetEnv(opts, cfg, wt.Slug, proxy.LoopbackWebhookURL(port, cfg.Project, wt.Slug), r.Masker); err != nil {
				return err
			}
		}
		res, err = db.Provision(ctx, opts, true)
	}
	if err != nil {
		return err
	}
	flush := flushRedis()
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

// redisFlusher names this worktree's Redis lease before the database reset and
// returns what empties it once the reset has succeeded. The daemon owns the leases.
func (r *Runner) redisFlusher(ctx context.Context, wt *gitwt.Info, cfg *config.Config) (func() string, error) {
	if wt.IsMain || !cfg.Guard.RedisIsolate || !envfile.ReadRedis(envfile.Load(wt.MainRepoPath, cfg.Env.Files, r.Masker)).Present {
		return func() string { return "" }, nil
	}
	failed := func(err error) string { return "failed: " + r.Masker.Scrub(err.Error()) }
	port, err := config.MachinePort(r.HomeDir, cfg.Proxy.Port)
	var generation, status string
	if err == nil {
		generation, status, err = daemon.RedisLeaseGeneration(ctx, r.HomeDir, port, wt.WorktreePath, wt.Branch)
	}
	// An older daemon stops the reset before data changes; one that is merely
	// unreachable only costs the flush.
	var coded *aperr.Error
	if errors.As(err, &coded) && coded.Code == "DAEMON_OUTDATED" {
		return nil, err
	}
	return func() string {
		if err != nil {
			return failed(err)
		}
		if generation == "" {
			return status
		}
		status, err := daemon.FlushRedis(ctx, r.HomeDir, port, wt.WorktreePath, wt.Branch, generation)
		if err != nil {
			return failed(err)
		}
		return status
	}, nil
}
