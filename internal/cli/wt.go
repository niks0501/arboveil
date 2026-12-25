package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func (r *Runner) cmdWT(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return aperr.New("WT_MISSING_SUBCOMMAND", "worktree subcommand is required", "arboveil wt <new|rm> <branch>")
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	switch sub {
	case "new", "add":
		return r.cmdWTNew(ctx, rest)
	case "rm", "remove", "delete":
		return r.cmdWTRemove(ctx, rest)
	default:
		return aperr.New("WT_UNKNOWN_SUBCOMMAND", fmt.Sprintf("unknown wt subcommand %q", sub), "arboveil wt <new|rm> <branch>")
	}
}

func (r *Runner) cmdWTNew(ctx context.Context, args []string) error {
	var branch, baseRef, customPath string
	startUp := false
	noHydrate := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--base" && i+1 < len(args):
			i++
			baseRef = args[i]
		case strings.HasPrefix(a, "--base="):
			baseRef = strings.TrimPrefix(a, "--base=")
		case a == "--path" && i+1 < len(args):
			i++
			customPath = args[i]
		case strings.HasPrefix(a, "--path="):
			customPath = strings.TrimPrefix(a, "--path=")
		case a == "--up":
			startUp = true
		case a == "--no-hydrate":
			noHydrate = true
		case strings.HasPrefix(a, "-"):
			return aperr.New("INVALID_FLAG", fmt.Sprintf("unknown flag %q", a), "arboveil wt new <branch> [--base <ref>] [--path <dir>] [--up]")
		case branch == "":
			branch = a
		default:
			return aperr.New("INVALID_ARGS", fmt.Sprintf("unexpected argument %q", a), "arboveil wt new <branch>")
		}
	}

	if strings.TrimSpace(branch) == "" {
		return aperr.New("WT_MISSING_BRANCH", "branch name is required", "arboveil wt new <branch> --json")
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	if existing, ferr := gitwt.FindWorktree(wt.MainRepoPath, branch); ferr == nil {
		return aperr.New("WORKTREE_ALREADY_EXISTS",
			fmt.Sprintf("branch %q is already checked out at %s", branch, existing.WorktreePath),
			fmt.Sprintf("arboveil wt rm %s --json", branch))
	}

	targetPath := customPath
	if targetPath == "" {
		targetPath = filepath.Join(filepath.Dir(wt.MainRepoPath), filepath.Base(wt.MainRepoPath)+"-"+gitwt.Slug(branch))
	} else if !filepath.IsAbs(targetPath) {
		targetPath = filepath.Join(r.Cwd, targetPath)
	}
	targetPath = gitwt.NormalizePath(targetPath)

	newWT, err := gitwt.CreateWorktree(ctx, wt.MainRepoPath, branch, targetPath, baseRef)
	if err != nil {
		return err
	}

	if !noHydrate {
		_, _, cfgErr := config.Load(newWT.WorktreePath, newWT.MainRepoPath, r.CfgPath)
		if cfgErr != nil && aperr.From(cfgErr).Code != "CONFIG_NOT_FOUND" {
			return cfgErr
		}
		if cfgErr == nil {
			opts := daemon.HydrateOptions{}
			if startUp {
				opts.TimeoutSec = 30
			}
			out, herr := r.performHydrateAt(ctx, newWT.WorktreePath, opts)
			if herr != nil {
				return herr
			}
			if r.JSONOut {
				payload := map[string]any{
					"ok":                  true,
					"created":             true,
					"hydrated":            true,
					"branch":              out.Worktree.Branch,
					"worktree_path":       out.Worktree.WorktreePath,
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
				if startUp {
					payload["services"] = out.Services
					payload["reused"] = out.Reused
				}
				r.emitJSON(payload)
				return nil
			}
			fmt.Fprintf(r.Stdout, "Created and hydrated %s at %s\n", out.Worktree.Branch, out.Worktree.WorktreePath)
			fmt.Fprintf(r.Stdout, "Origin: %s\n", out.Origin)
			return nil
		}
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":            true,
			"created":       true,
			"hydrated":      false,
			"branch":        newWT.Branch,
			"worktree_path": newWT.WorktreePath,
			"worktree":      newWT,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Created worktree %s at %s\n", newWT.Branch, newWT.WorktreePath)
	return nil
}

func (r *Runner) cmdWTRemove(ctx context.Context, args []string) error {
	var targetArg string
	force := false

	for _, a := range args {
		switch {
		case a == "--force" || a == "-f":
			force = true
		case strings.HasPrefix(a, "-"):
			return aperr.New("INVALID_FLAG", fmt.Sprintf("unknown flag %q", a), "arboveil wt rm <branch> [--force]")
		case targetArg == "":
			targetArg = a
		default:
			return aperr.New("INVALID_ARGS", fmt.Sprintf("unexpected argument %q", a), "arboveil wt rm <branch> [--force]")
		}
	}

	if strings.TrimSpace(targetArg) == "" {
		return aperr.New("WT_MISSING_TARGET", "branch or worktree path is required", "arboveil wt rm <branch> --json")
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	target, err := gitwt.FindWorktree(wt.MainRepoPath, targetArg)
	if err != nil {
		return err
	}
	if target.IsMain {
		return aperr.New("WORKTREE_IS_MAIN",
			fmt.Sprintf("cannot remove main repository checkout at %s", target.WorktreePath),
			"specify a linked worktree branch")
	}

	if !force {
		dirty, derr := gitwt.IsDirty(ctx, target.WorktreePath)
		if derr != nil {
			return aperr.Wrap(derr, "WORKTREE_GIT_CHECK_FAILED",
				fmt.Sprintf("failed to check uncommitted changes for %q: %v", target.Branch, derr),
				fmt.Sprintf("arboveil wt rm %s --force", targetArg))
		}
		if dirty {
			return aperr.New("WORKTREE_DIRTY",
				fmt.Sprintf("worktree %q (%s) has uncommitted changes", target.Branch, target.WorktreePath),
				fmt.Sprintf("commit or stash changes, or run: arboveil wt rm %s --force", targetArg))
		}
		unpushed, uerr := gitwt.HasUnpushedCommits(ctx, target.WorktreePath, target.Branch)
		if uerr != nil {
			return aperr.Wrap(uerr, "WORKTREE_GIT_CHECK_FAILED", fmt.Sprintf("failed to check unpushed commits for %q: %v", target.Branch, uerr), fmt.Sprintf("arboveil wt rm %s --force", targetArg))
		}
		if unpushed {
			return aperr.New("WORKTREE_UNPUSHED_COMMITS",
				fmt.Sprintf("worktree %q (%s) has unpushed commits", target.Branch, target.WorktreePath),
				fmt.Sprintf("push your commits, or run: arboveil wt rm %s --force", targetArg))
		}
	}

	// Clean arboveil runtime state (services, DB clone, junctions, .arboveil dir) before removing the git worktree.
	cfg, _, cfgErr := config.Load(target.WorktreePath, target.MainRepoPath, r.CfgPath)
	if cfgErr == nil {
		runPreCleanHooks(target.WorktreePath, cfg, r.Masker)
	}

	var cleanRes daemon.CleanResult
	if hasDaemonOrState(r.HomeDir) {
		port := config.DefaultProxyPort
		if cfg != nil {
			port = cfg.Proxy.Port
		}
		port, err = config.MachinePort(r.HomeDir, port)
		if err != nil {
			return err
		}
		cleanRes, err = daemon.Clean(ctx, r.HomeDir, port, target.WorktreePath)
		if err != nil {
			return err
		}
	}
	_ = os.RemoveAll(filepath.Join(target.WorktreePath, ".arboveil"))

	// Release our own CWD handle on Windows if invoked from inside the worktree being deleted.
	if procCwd, cerr := os.Getwd(); cerr == nil {
		normCwd := gitwt.NormalizePath(procCwd)
		if gitwt.PathEqual(normCwd, target.WorktreePath) || strings.HasPrefix(strings.ToLower(normCwd), strings.ToLower(target.WorktreePath)+string(filepath.Separator)) {
			_ = os.Chdir(target.MainRepoPath)
		}
	}

	// Since arboveil already enforced dirty + unpushed checks when !force, remove cleanly even if gitignored .env files were written by hydrate.
	if err := gitwt.RemoveWorktree(ctx, target.MainRepoPath, target.WorktreePath, true); err != nil {
		return err
	}

	if r.JSONOut {
		r.emitJSON(withRedisFlush(map[string]any{
			"ok":             true,
			"removed":        true,
			"branch":         target.Branch,
			"worktree_path":  target.WorktreePath,
			"slug":           target.Slug,
			"db_dropped":     cleanRes.DBName,
			"unlinked_paths": cleanRes.Unlinked,
		}, cleanRes.RedisFlush))
		return nil
	}
	fmt.Fprintf(r.Stdout, "Removed worktree %s (%s)\n", target.Branch, target.WorktreePath)
	r.printRedisFlush(cleanRes.RedisFlush)
	return nil
}
