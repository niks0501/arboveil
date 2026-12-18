package cli

import (
	"context"
	"fmt"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/shell"
)

func (r *Runner) cmdClean(ctx context.Context, args []string) error {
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
		r.emitJSON(map[string]any{
			"ok":             true,
			"worktree":       wt.WorktreePath,
			"slug":           wt.Slug,
			"db_dropped":     dbName,
			"unlinked_paths": unlinked,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Cleaned worktree %s\n", wt.Slug)
	return nil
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
