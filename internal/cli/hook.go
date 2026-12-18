package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type hookPayload struct {
	Cwd          string `json:"cwd"`
	WorktreePath string `json:"worktree_path"`
}

func (r *Runner) cmdHook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return aperr.New("HOOK_MISSING_EVENT", "hook event name is required", "arboveil hook <session-start|worktree-remove|post-checkout>")
	}
	event := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	payload := readHookPayload(r.Stdin, r.IsTTY)

	switch event {
	case "session-start":
		return r.hookHydrate(ctx, event, payload)
	case "post-checkout":
		// Git invokes: post-checkout <prev-head> <new-head> <flag> where flag=0 is a file checkout.
		if len(rest) >= 3 && rest[2] == "0" {
			r.emitHookSkipped(event, "file checkout")
			return nil
		}
		return r.hookHydrate(ctx, event, payload)
	case "worktree-remove":
		return r.hookWorktreeRemove(ctx, rest, payload)
	default:
		return aperr.New("HOOK_UNKNOWN_EVENT", fmt.Sprintf("unknown hook event %q", event), "arboveil hook <session-start|worktree-remove|post-checkout>")
	}
}

func (r *Runner) hookHydrate(ctx context.Context, event string, payload hookPayload) error {
	targetCwd := r.Cwd
	if !r.cwdExplicit {
		if payload.WorktreePath != "" {
			targetCwd = payload.WorktreePath
		} else if payload.Cwd != "" {
			targetCwd = payload.Cwd
		}
	}

	wt, err := gitwt.Detect(targetCwd)
	if err != nil {
		r.emitHookSkipped(event, "not inside a git repository")
		return nil
	}
	if _, _, cfgErr := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath); cfgErr != nil {
		if aperr.From(cfgErr).Code == "CONFIG_NOT_FOUND" {
			r.emitHookSkipped(event, "arboveil.toml not found")
			return nil
		}
		return cfgErr
	}

	out, err := r.performHydrateAt(ctx, targetCwd, daemon.HydrateOptions{})
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":          true,
			"event":       event,
			"worktree":    out.Worktree.Slug,
			"origin":      out.Origin,
			"duration_ms": out.DurationMS,
		})
	}
	return nil
}

func (r *Runner) hookWorktreeRemove(ctx context.Context, args []string, payload hookPayload) error {
	targetPath := ""
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && targetPath == "" {
			targetPath = a
		}
	}
	if targetPath == "" {
		if payload.WorktreePath != "" {
			targetPath = payload.WorktreePath
		} else if !r.cwdExplicit && payload.Cwd != "" {
			targetPath = payload.Cwd
		} else {
			targetPath = r.Cwd
		}
	}

	wt, wtErr := gitwt.Detect(targetPath)
	var worktreePath, mainRepoPath string
	if wtErr == nil {
		worktreePath = wt.WorktreePath
		mainRepoPath = wt.MainRepoPath
	} else {
		// Claude Code may invoke WorktreeRemove after removing the worktree directory or from main repo cwd.
		fallbackDir := r.Cwd
		if !r.cwdExplicit && payload.Cwd != "" {
			fallbackDir = payload.Cwd
		}
		mainWt, merr := gitwt.Detect(fallbackDir)
		if merr != nil {
			r.emitHookSkipped("worktree-remove", "not inside a git repository")
			return nil
		}
		worktreePath = gitwt.NormalizePath(targetPath)
		mainRepoPath = mainWt.MainRepoPath
	}

	cfg, _, cfgErr := config.Load(worktreePath, mainRepoPath, r.CfgPath)
	if cfgErr != nil {
		if aperr.From(cfgErr).Code == "CONFIG_NOT_FOUND" {
			r.emitHookSkipped("worktree-remove", "arboveil.toml not found")
			return nil
		}
		return cfgErr
	}

	if _, statErr := os.Stat(worktreePath); statErr == nil {
		runPreCleanHooks(worktreePath, cfg, r.Masker)
	}

	var result daemon.CleanResult
	if hasDaemonOrState(r.HomeDir) {
		port, err := config.MachinePort(r.HomeDir, cfg.Proxy.Port)
		if err != nil {
			return err
		}
		result, err = daemon.Clean(ctx, r.HomeDir, port, worktreePath)
		if err != nil {
			return err
		}
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":             true,
			"event":          "worktree-remove",
			"worktree":       worktreePath,
			"db_dropped":     result.DBName,
			"unlinked_paths": result.Unlinked,
		})
	}
	return nil
}

func (r *Runner) emitHookSkipped(event, reason string) {
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":      true,
			"skipped": true,
			"event":   event,
			"reason":  reason,
		})
	}
}

func hasDaemonOrState(homeDir string) bool {
	if _, err := os.Stat(daemon.MetaPath(homeDir)); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(homeDir, "state.db")); err == nil {
		return true
	}
	return false
}

// readHookPayload reads an optional JSON object from stdin with a short deadline so empty or open pipes never hang.
func readHookPayload(stdin io.Reader, isTTY bool) hookPayload {
	if stdin == nil || isTTY {
		return hookPayload{}
	}
	ch := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(stdin, 64*1024))
		ch <- b
	}()
	var raw []byte
	select {
	case raw = <-ch:
	case <-time.After(50 * time.Millisecond):
		return hookPayload{}
	}
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return hookPayload{}
	}
	var p hookPayload
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return hookPayload{}
	}
	return p
}
