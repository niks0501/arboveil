package cli

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func (r *Runner) cmdLS(ctx context.Context, args []string) error {
	showAll := slices.Contains(args, "--all")
	summary := slices.Contains(args, "--summary")
	overlaps := slices.Contains(args, "--overlaps")

	started := time.Now()
	project := ""
	fallback := config.DefaultProxyPort
	if wt, e := gitwt.Detect(r.Cwd); e == nil {
		if cfg, _, e := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath); e == nil {
			fallback = cfg.Proxy.Port
			if !showAll {
				project = cfg.Project
			}
		}
	}
	port, e := config.MachinePort(r.HomeDir, fallback)
	if e != nil {
		return e
	}
	fleet, e := daemon.Worktrees(ctx, r.HomeDir, port, daemon.Query{Project: project, Refresh: slices.Contains(args, "--refresh"), Overlaps: overlaps})
	if e != nil {
		return e
	}
	items, reaped := fleet.Worktrees, fleet.Reaped
	if r.JSONOut && summary {
		rows := make([]lsSummary, len(items))
		for i, it := range items {
			rows[i] = summarizeItem(it)
		}
		r.emitJSON(map[string]any{"ok": true, "count": len(rows), "summary": true, "worktrees": rows})
		return nil
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":          true,
			"count":       len(items),
			"duration_ms": float64(time.Since(started)) / float64(time.Millisecond),
			"worktrees":   items,
			"reaped":      reaped,
		})
		return nil
	}
	if len(items) == 0 {
		fmt.Fprintln(r.Stdout, "No active worktrees.")
		return nil
	}
	for _, it := range items {
		dirty := "unknown"
		if !it.Checked.IsZero() {
			dirty = fmt.Sprint(it.Dirty)
		}
		git := ""
		if it.Base != "" {
			git = fmt.Sprintf("  ahead=%d  behind=%d", it.Ahead, it.Behind)
		}
		if n := len(it.Overlaps); n > 0 {
			git += fmt.Sprintf("  overlaps=%d", n)
		}
		fmt.Fprintf(r.Stdout, "%-24s %-16s %s  db=%s  dirty=%s%s\n", it.Slug, it.Branch, it.Origin, it.DBName, dirty, git)
		if summary {
			continue
		}
		for _, o := range it.Overlaps {
			for _, path := range o.Paths {
				fmt.Fprintf(r.Stdout, "    also changed by %s: %s\n", o.Slug, r.Masker.Scrub(path))
			}
		}
	}
	return nil
}

// lsSummary is the part of a worktree an agent needs to choose where to look.
type lsSummary struct {
	Slug         string            `json:"slug"`
	Branch       string            `json:"branch"`
	Origin       string            `json:"origin"`
	PreviewState string            `json:"preview_state"`
	Dirty        *bool             `json:"dirty,omitempty"` // absent until Git has been read
	Ahead        int               `json:"ahead"`
	Behind       int               `json:"behind"`
	Overlaps     int               `json:"overlaps"`
	Services     map[string]string `json:"services"`
}

func summarizeItem(it daemon.Item) lsSummary {
	s := lsSummary{Slug: it.Slug, Branch: it.Branch, Origin: it.Origin, PreviewState: it.PreviewState,
		Ahead: it.Ahead, Behind: it.Behind, Overlaps: len(it.Overlaps), Services: map[string]string{}}
	if !it.Checked.IsZero() {
		s.Dirty = &it.Dirty
	}
	for _, svc := range it.Services {
		s.Services[svc.Name] = svc.Status
	}
	return s
}

func (r *Runner) cmdStatus(ctx context.Context) error {
	wt, e := gitwt.Detect(r.Cwd)
	if e != nil {
		return e
	}
	fallback := config.DefaultProxyPort
	if cfg, _, e := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath); e == nil {
		fallback = cfg.Proxy.Port
	}
	port, e := config.MachinePort(r.HomeDir, fallback)
	if e != nil {
		return e
	}
	fleet, e := daemon.Worktrees(ctx, r.HomeDir, port, daemon.Query{Path: wt.WorktreePath})
	if e != nil {
		return e
	}
	if len(fleet.Worktrees) == 0 {
		return aperr.New("NOT_HYDRATED", "worktree has no lease", "arboveil hydrate --json")
	}
	item := fleet.Worktrees[0]
	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": true, "daemon_pid": fleet.PID, "proxy_port": fleet.ProxyPort,
			"worktree": wt, "origin": item.Origin, "project": item.Project,
			"inbox_url": item.InboxURL, "smtp_port": item.SMTPPort, "redis_db": item.RedisDB,
			"redis_mode": item.RedisMode, "worktree_slot": item.WorktreeSlot,
			"recent_5xx": fleet.Recent5xx, "inbox_unread": fleet.InboxUnread,
			"preview_state": item.PreviewState,
			"services":      item.Services, "browser_profile_dir": item.BrowserProfileDir,
			"database": map[string]string{"mode": item.DBMode, "name": item.DBName, "path": item.DBPath}})
	} else {
		fmt.Fprintln(r.Stdout, item.Origin)
		for _, s := range item.Services {
			fmt.Fprintln(r.Stdout, s.Name, s.Status, s.PID)
		}
	}
	return nil
}

func (r *Runner) cmdGC(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "--db" {
		return r.cmdGCDatabases(ctx, args[1:])
	}
	keep := 0
	var err error
	if len(args) == 3 && args[1] == "--keep" {
		keep, err = strconv.Atoi(args[2])
	} else if len(args) != 1 {
		keep = -1
	}
	if keep < 0 || err != nil || args[0] != "--deps" {
		return gcUsage()
	}
	port, e := config.MachinePort(r.HomeDir, config.DefaultProxyPort)
	if e != nil {
		return e
	}
	removed, e := daemon.Collect(ctx, r.HomeDir, port, keep)
	if e != nil {
		return e
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": true, "removed": removed})
	} else {
		fmt.Fprintf(r.Stdout, "Removed %d unused dependency pools.\n", len(removed))
	}
	return nil
}

func gcUsage() error {
	return aperr.New("GC_USAGE", "expected --deps [--keep N] or --db [--keep-templates N] [--dry-run]", "arboveil gc --db --dry-run")
}

func (r *Runner) cmdGCDatabases(ctx context.Context, args []string) error {
	var q daemon.DBGCRequest
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--dry-run":
			q.DryRun = true
		case args[i] == "--keep-templates" && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return gcUsage()
			}
			q.KeepTemplates = n
		default:
			return gcUsage()
		}
	}
	port, err := config.MachinePort(r.HomeDir, config.DefaultProxyPort)
	if err != nil {
		return err
	}
	out, err := daemon.CollectDB(ctx, r.HomeDir, port, q)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": true, "removed": out.Removed, "dry_run": q.DryRun, "skipped": out.Skipped})
		return nil
	}
	verb := "Removed"
	if q.DryRun {
		verb = "Would remove"
	}
	fmt.Fprintf(r.Stdout, "%s %d unused databases.\n", verb, len(out.Removed))
	for _, name := range out.Removed {
		fmt.Fprintln(r.Stdout, " ", name)
	}
	for _, skip := range out.Skipped {
		fmt.Fprintf(r.Stdout, "Skipped %s: %s\n", skip.Name, skip.Reason)
	}
	return nil
}
