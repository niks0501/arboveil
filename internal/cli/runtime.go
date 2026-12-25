package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func (r *Runner) performHydrate(ctx context.Context, opts daemon.HydrateOptions) (*daemon.Hydration, error) {
	return r.performHydrateAt(ctx, r.Cwd, opts)
}

func (r *Runner) performHydrateAt(ctx context.Context, cwd string, opts daemon.HydrateOptions) (*daemon.Hydration, error) {
	start := time.Now()
	wt, e := gitwt.Detect(cwd)
	if e != nil {
		return nil, e
	}
	cfg, path, e := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
	if e != nil {
		return nil, e
	}
	port, e := config.MachinePort(r.HomeDir, cfg.Proxy.Port)
	if e != nil {
		return nil, e
	}
	cfg.Proxy.Port = port
	if len(cfg.Env.Ports) > 0 {
		r.logf("[env].ports is deprecated and ignored; use service PORT instead")
	}
	out, e := daemon.Hydrate(ctx, r.HomeDir, wt, cfg, path, opts)
	if e != nil {
		return nil, e
	}
	for k, v := range out.MergedEnv {
		r.Masker.AddEnv(k, v)
	}
	out.Config = cfg
	if opts.TimeoutSec == 0 {
		out.DurationMS = time.Since(start).Milliseconds()
	}
	return out, nil
}

func (r *Runner) cmdHydrate(ctx context.Context, args []string) error {
	freshDeps := false
	for _, a := range args {
		if a == "--fresh-deps" {
			freshDeps = true
		}
	}
	out, err := r.performHydrate(ctx, daemon.HydrateOptions{Fresh: freshDeps})
	if err != nil {
		return err
	}
	if r.JSONOut {
		payload := map[string]any{
			"ok":                  true,
			"project":             out.Config.Project,
			"worktree":            out.Worktree,
			"origin":              out.Origin,
			"inbox_url":           out.InboxURL,
			"webhook_url":         out.WebhookURL,
			"smtp_port":           out.SMTPPort,
			"redis_db":            out.RedisDB,
			"redis_mode":          out.RedisMode,
			"worktree_slot":       out.WorktreeSlot,
			"storage_path":        out.StoragePath,
			"browser_profile_dir": out.BrowserProfileDir,
			"database":            out.Database,
			"deps":                out.Deps,
			"env_files":           out.EnvFiles,
			"copied_files":        out.CopiedFiles,
			"duration_ms":         out.DurationMS,
		}
		if len(out.SharedServices) > 0 {
			payload["shared_services"] = out.SharedServices
		}
		r.emitJSON(payload)
		return nil
	}
	fmt.Fprintf(r.Stdout, "Hydrated %s (%dms)\n", out.Worktree.Slug, out.DurationMS)
	fmt.Fprintf(r.Stdout, "Origin: %s\nInbox:  %s%s\n", out.Origin, out.InboxURL, smtpNote(out.SMTPPort))
	return nil
}

func (r *Runner) cmdUp(ctx context.Context, args []string) error {
	freshDeps := false
	started := time.Now()
	restart := false
	timeoutSec := 30
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--restart":
			restart = true
		case args[i] == "--fresh-deps":
			freshDeps = true
		case args[i] == "--timeout" && i+1 < len(args):
			i++
			if n, err := strconv.Atoi(strings.TrimSuffix(args[i], "s")); err == nil && n > 0 {
				timeoutSec = n
			}
		case strings.HasPrefix(args[i], "--timeout="):
			val := strings.TrimSuffix(strings.TrimPrefix(args[i], "--timeout="), "s")
			if n, err := strconv.Atoi(val); err == nil && n > 0 {
				timeoutSec = n
			}
		}
	}

	out, err := r.performHydrate(ctx, daemon.HydrateOptions{Fresh: freshDeps, Restart: restart || freshDeps, TimeoutSec: timeoutSec})
	if err != nil {
		return err
	}
	services := out.Services
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":                  true,
			"project":             out.Config.Project,
			"worktree":            out.Worktree,
			"origin":              out.Origin,
			"inbox_url":           out.InboxURL,
			"webhook_url":         out.WebhookURL,
			"smtp_port":           out.SMTPPort,
			"redis_db":            out.RedisDB,
			"redis_mode":          out.RedisMode,
			"worktree_slot":       out.WorktreeSlot,
			"storage_path":        out.StoragePath,
			"browser_profile_dir": out.BrowserProfileDir,
			"database":            out.Database,
			"deps":                out.Deps,
			"services":            services, "reused": out.Reused,
			"hydrate_ms":  out.DurationMS,
			"duration_ms": float64(time.Since(started)) / float64(time.Millisecond),
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Ready: %s\n", out.Origin)
	for _, s := range services {
		fmt.Fprintf(r.Stdout, "  - %-12s %s (pid %d, port %d)\n", s.Name, s.Origin, s.PID, s.Port)
	}
	fmt.Fprintf(r.Stdout, "Inbox: %s%s\n", out.InboxURL, smtpNote(out.SMTPPort))
	return nil
}

func (r *Runner) cmdDown(ctx context.Context, args []string) error {
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "worktree": wt.WorktreePath, "stopped": true, "note": "daemon not running"})
		} else {
			fmt.Fprintln(r.Stdout, "Daemon not running; no services to stop.")
		}
		return nil
	}
	if err := client.Down(ctx, wt.WorktreePath); err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{"ok": true, "worktree": wt.WorktreePath, "slug": wt.Slug, "stopped": true})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Stopped services for %s\n", wt.Slug)
	return nil
}

// smtpNote names the mail sink's address; a worktree without one has no port.
func smtpNote(port int) string {
	if port == 0 {
		return ""
	}
	return fmt.Sprintf(" (SMTP 127.0.0.1:%d)", port)
}
