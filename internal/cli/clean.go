package cli

import (
	"context"
	"fmt"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/shell"
)

func (r *Runner) cmdClean(ctx context.Context, args []string) error {
	merged, dryRun := false, false
	for _, a := range args {
		switch a {
		case "--merged":
			merged = true
		case "--dry-run":
			dryRun = true
		default:
			// Ignoring a misspelt --dry-run would clean for real.
			return aperr.New("INVALID_FLAG", fmt.Sprintf("clean does not take %q", a), "arboveil clean [--merged [--dry-run]]")
		}
	}
	if merged {
		return r.cleanMerged(ctx, dryRun)
	}
	if dryRun {
		return aperr.New("INVALID_FLAG", "--dry-run needs --merged", "arboveil clean --merged --dry-run")
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	cfg, _, cfgErr := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)

	// Run pre_clean hooks if config exists.
	if cfgErr == nil {
		runPreCleanHooks(wt.WorktreePath, cfg, r.Masker)
	}

	port := config.DefaultProxyPort
	if cfg != nil {
		port = cfg.Proxy.Port
	}
	port, err = config.MachinePort(r.HomeDir, port)
	if err != nil {
		return err
	}
	result, err := daemon.Clean(ctx, r.HomeDir, port, wt.WorktreePath)
	if err != nil {
		return err
	}
	dbName, unlinked := result.DBName, result.Unlinked
	if r.JSONOut {
		r.emitJSON(withRedisFlush(map[string]any{
			"ok":             true,
			"worktree":       wt.WorktreePath,
			"slug":           wt.Slug,
			"db_dropped":     dbName,
			"unlinked_paths": unlinked,
		}, result.RedisFlush))
		return nil
	}
	fmt.Fprintf(r.Stdout, "Cleaned worktree %s\n", wt.Slug)
	r.printRedisFlush(result.RedisFlush)
	return nil
}

func withRedisFlush(out map[string]any, status string) map[string]any {
	if status != "" {
		out["redis_flush"] = status
	}
	return out
}

func (r *Runner) printRedisFlush(status string) {
	if status != "" {
		fmt.Fprintf(r.Stdout, "Redis flush %s\n", status)
	}
}

func runPreCleanHooks(worktreePath string, cfg *config.Config, masker *redact.Masker) {
	if cfg == nil || len(cfg.Hooks.PreClean) == 0 {
		return
	}
	wtEnv := envfile.Load(worktreePath, cfg.Env.Files, masker)
	for _, hook := range cfg.Hooks.PreClean {
		_ = shell.RunHook(worktreePath, hook, wtEnv)
	}
}
