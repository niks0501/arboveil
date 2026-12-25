package cli

import (
	"context"
	"fmt"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// mergedEntry is one linked worktree as clean --merged saw it.
type mergedEntry struct {
	Worktree      string   `json:"worktree"`
	Branch        string   `json:"branch"`
	Slug          string   `json:"slug"`
	Action        string   `json:"action"` // cleaned | would_clean | skipped | failed
	Reason        string   `json:"reason,omitempty"`
	DBDropped     string   `json:"db_dropped,omitempty"`
	UnlinkedPaths []string `json:"unlinked_paths,omitempty"`
	RedisFlush    string   `json:"redis_flush,omitempty"`
}

// cleanMerged releases the runtime of every hydrated linked worktree whose work
// is already in the default branch. It never removes a checkout or a branch.
func (r *Runner) cleanMerged(ctx context.Context, dryRun bool) error {
	current, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	entries, err := gitwt.ListWorktrees(current.MainRepoPath)
	if err != nil {
		return aperr.Wrap(err, "GIT_WORKTREE_LIST_FAILED", "failed to list git worktrees: "+err.Error(), "git worktree list")
	}
	fallback := config.DefaultProxyPort
	if cfg, _, err := config.Load(current.WorktreePath, current.MainRepoPath, r.CfgPath); err == nil {
		fallback = cfg.Proxy.Port
	}
	port, err := config.MachinePort(r.HomeDir, fallback)
	if err != nil {
		return err
	}
	fleet, err := daemon.Worktrees(ctx, r.HomeDir, port, daemon.Query{})
	if err != nil {
		return err
	}
	leased := map[string]bool{}
	for _, w := range fleet.Worktrees {
		leased[gitwt.NormalizePath(w.WorktreePath)] = true
	}

	results := []mergedEntry{}
	failed := false
	for _, e := range entries {
		if e.Bare || gitwt.PathEqual(e.Path, current.MainRepoPath) {
			continue
		}
		item := mergedEntry{Worktree: e.Path, Branch: e.Branch, Slug: gitwt.Slug(e.Branch), Action: "skipped"}
		switch {
		case e.Prunable:
			item.Reason = "checkout is missing; arboveil gc releases it"
		case e.Detached:
			item.Reason = "detached HEAD"
		case !leased[gitwt.NormalizePath(e.Path)]:
			item.Reason = "not hydrated"
		default:
			item.Reason = mergeBlocker(ctx, e)
		}
		if item.Reason != "" {
			results = append(results, item)
			continue
		}
		wt, err := gitwt.Detect(e.Path)
		if err != nil {
			item.Action, item.Reason, failed = "failed", err.Error(), true
			results = append(results, item)
			continue
		}
		item.Slug = wt.Slug
		if dryRun {
			item.Action = "would_clean"
			results = append(results, item)
			continue
		}
		cfg, _, cfgErr := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
		if cfgErr == nil {
			runPreCleanHooks(wt.WorktreePath, cfg, r.Masker)
		}
		out, err := daemon.Clean(ctx, r.HomeDir, port, wt.WorktreePath)
		if err != nil {
			item.Action, item.Reason, failed = "failed", r.Masker.Scrub(err.Error()), true
		} else {
			item.Action, item.DBDropped, item.UnlinkedPaths, item.RedisFlush = "cleaned", out.DBName, out.Unlinked, out.RedisFlush
		}
		results = append(results, item)
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": !failed, "dry_run": dryRun, "merged": results})
	} else {
		if len(results) == 0 {
			fmt.Fprintln(r.Stdout, "No linked worktrees.")
		}
		for _, item := range results {
			fmt.Fprintf(r.Stdout, "%-11s %-24s %s\n", item.Action, item.Branch, item.Reason)
		}
	}
	if failed {
		return silentExitError{code: 1}
	}
	return nil
}

// mergeBlocker says why a worktree is not safe to release, or "" when it is.
func mergeBlocker(ctx context.Context, e gitwt.WorktreeEntry) string {
	dirty, err := gitwt.IsDirty(ctx, e.Path)
	switch {
	case err != nil:
		return "git status failed: " + err.Error()
	case dirty:
		return "uncommitted changes"
	case !gitwt.IsMergedWork(ctx, e.Path, e.Branch):
		return "not merged into the default branch"
	}
	return ""
}
