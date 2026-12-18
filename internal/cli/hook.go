package cli

import (
	"context"
	"crypto/sha256"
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
	"github.com/niks0501/arboveil/internal/onboarding"
)

type hookPayload struct {
	Cwd, WorktreePath, Event, Source, ID string
	Data                                 map[string]any
	Invalid                              bool
}

func (r *Runner) cmdHook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return aperr.New("HOOK_MISSING_EVENT", "hook event name is required", "arboveil hook <session-start|worktree-remove|post-checkout>")
	}
	event := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	var payload hookPayload
	if event == "session-start" || event == "worktree-remove" {
		payload = readHookPayload(r.Stdin, r.IsTTY)
	}
	if event == "session-start" && len(rest) > 0 {
		if len(rest) != 1 {
			return aperr.New("INVALID_FLAG", "expected one startup host", "arboveil help")
		}
		return r.nativeStartup(ctx, rest[0], payload)
	}
	if payload.Invalid {
		r.emitHookSkipped(event, "invalid input")
		return nil
	}

	switch event {
	case "session-start":
		if payload.Data != nil {
			if !payload.trusted() || payload.Cwd == "" || payload.Event != "" && payload.Event != "SessionStart" || payload.Source != "" && payload.Source != "startup" || !sameCheckout(r.Cwd, payload.Cwd) || payload.WorktreePath != "" && !sameCheckout(payload.Cwd, payload.WorktreePath) {
				r.emitHookSkipped(event, "ambiguous startup")
				return nil
			}
		}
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
	targetPath := payload.WorktreePath
	if len(args) == 1 && targetPath == "" && payload.Data == nil {
		targetPath = args[0]
	} else if len(args) > 0 {
		targetPath = ""
	}
	if !validRemoval(r.Cwd, targetPath, payload) {
		r.emitHookSkipped("worktree-remove", "expected an explicit registered linked worktree")
		return nil
	}
	wt, err := gitwt.Detect(targetPath)
	if err != nil {
		return err
	}
	worktreePath, mainRepoPath := wt.WorktreePath, wt.MainRepoPath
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

func sameCheckout(base, path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	a, e := gitwt.Detect(base)
	if e != nil {
		return false
	}
	b, e := gitwt.Detect(path)
	return e == nil && gitwt.PathEqual(a.WorktreePath, b.WorktreePath)
}

func registered(wt *gitwt.Info) bool {
	entries, err := gitwt.ListWorktrees(wt.MainRepoPath)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.Prunable && !e.Bare && gitwt.PathEqual(e.Path, wt.WorktreePath) {
			return true
		}
	}
	return false
}

func validRemoval(cwd, target string, p hookPayload) bool {
	if !filepath.IsAbs(target) || p.Event != "" && p.Event != "WorktreeRemove" || os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		return false
	}
	if p.Data != nil && (!sameCheckout(cwd, p.Cwd) || p.Data["workspacePaths"] != nil || p.Data["hookEventName"] != nil || p.Data["worktreePath"] != nil || p.Source != "" || !p.trusted()) {
		return false
	}
	base, err := gitwt.Detect(cwd)
	if err != nil {
		return false
	}
	wt, err := gitwt.Detect(target)
	return err == nil && (base.IsMain || gitwt.PathEqual(base.WorktreePath, wt.WorktreePath)) && !wt.IsMain && gitwt.PathEqual(target, wt.WorktreePath) && gitwt.PathEqual(base.GitCommonDir, wt.GitCommonDir) && registered(wt)
}

// A timed-out or truncated pipe is not the same as an intentional empty stdin.
func readHookPayload(stdin io.Reader, isTTY bool) hookPayload {
	if stdin == nil || isTTY {
		return hookPayload{}
	}
	const limit = 1 << 20
	ch := make(chan []byte, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(stdin, limit+1))
		if err != nil {
			b = nil
		}
		ch <- b
	}()
	bad := hookPayload{Invalid: true}
	var raw []byte
	select {
	case raw = <-ch:
	case <-time.After(2 * time.Second):
		return bad
	}
	if raw == nil || len(raw) > limit {
		return bad
	}
	if len(raw) == 0 {
		return hookPayload{}
	}
	m, ok := onboarding.DecodeObject(raw)
	if !ok {
		return bad
	}
	p := hookPayload{Data: m}
	fields := map[string]*string{"cwd": &p.Cwd, "worktree_path": &p.WorktreePath, "hook_event_name": &p.Event, "session_id": &p.ID, "source": &p.Source}
	for name, dest := range fields {
		for key := range m {
			if key != name && strings.EqualFold(key, name) {
				return bad
			}
		}
		if val, set := m[name]; set {
			s, ok := val.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return bad
			}
			*dest = s
		}
	}
	return p
}

func (p hookPayload) trusted() bool {
	for _, key := range []string{"trusted", "isTrusted", "workspaceTrusted", "workspace_trusted", "isWorkspaceTrusted"} {
		if v, set := p.Data[key]; set && v != true {
			return false
		}
	}
	return true
}

func (r *Runner) nativeStartup(ctx context.Context, host string, p hookPayload) error {
	switch host {
	case "gemini", "codex", "claude", "antigravity":
	default:
		return aperr.New("UNKNOWN_HARNESS", "unknown startup host", "arboveil help")
	}
	// No agent context, permission decisions or diagnostic JSON on the hook channel.
	r.JSONOut = false
	if host == "gemini" || host == "antigravity" {
		defer fmt.Fprintln(r.Stdout, "{}")
	}
	if p.Invalid || !filepath.IsAbs(p.Cwd) || r.CfgPath != "" || os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		return nil
	}
	if !p.trusted() {
		return nil
	}
	if host == "antigravity" {
		paths, _ := p.Data["workspacePaths"].([]any)
		if len(paths) != 1 || p.Data["hookEventName"] != "SessionStart" || p.Event != "" || p.ID != "" || p.Source != "" {
			return nil
		}
		root, _ := paths[0].(string)
		p.ID, _ = p.Data["conversationId"].(string)
		if !sameCheckout(p.Cwd, root) || (r.cwdExplicit && !sameCheckout(r.Cwd, p.Cwd)) {
			return nil
		}
		if id, set := p.Data["rootConversationId"]; set && id != p.ID {
			return nil
		}
	} else if p.Event != "SessionStart" || p.Source != "startup" || !sameCheckout(r.Cwd, p.Cwd) || p.Data["workspacePaths"] != nil || p.Data["hookEventName"] != nil {
		return nil
	}
	if strings.TrimSpace(p.ID) == "" || p.WorktreePath != "" && !sameCheckout(p.Cwd, p.WorktreePath) {
		return nil
	}
	wt, err := gitwt.Detect(p.Cwd)
	if err != nil || !registered(wt) {
		return nil
	}
	home := gitwt.NormalizePath(r.HomeDir)
	cfg, path := onboarding.ApprovedStartup(wt, home, host)
	if cfg == nil {
		return nil
	}
	// Atomic claim covers parallel delivery as well as a later replay. A failed
	// hydrate can already have run project commands, so retries must be explicit.
	name := fmt.Sprintf("startup/session-%x", sha256.Sum256([]byte(wt.WorktreePath+"\x00"+host+"\x00"+p.ID)))
	user, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer user.Close()
	f, err := user.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	cfg.Proxy.Port, err = config.MachinePort(home, cfg.Proxy.Port)
	if err == nil {
		_, err = daemon.Hydrate(ctx, home, wt, cfg, path, daemon.HydrateOptions{})
	}
	if err != nil {
		return aperr.New("STARTUP_FAILED", "startup hydration failed; check the worktree explicitly", "arboveil doctor")
	}
	return nil
}
