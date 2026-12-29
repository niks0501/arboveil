package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
	"github.com/niks0501/arboveil/internal/onboarding"
)

const defaultHookTimeout = 8 * time.Second

type hookPayload struct {
	Cwd, WorktreePath, Event, Source, ID string
	Data                                 map[string]any
	Invalid                              bool
	Drift                                bool
	DriftReason                          string
	TimedOut                             bool
}

func parseHookFlags(args []string) (failOpen bool, rest []string) {
	failOpen = true
	for _, a := range args {
		switch a {
		case "--fail-open":
			failOpen = true
		case "--fail-open=true":
			failOpen = true
		case "--fail-open=false":
			failOpen = false
		case "--strict":
			failOpen = false
		default:
			rest = append(rest, a)
		}
	}
	return failOpen, rest
}

func hookTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("ARBOVEIL_HOOK_TIMEOUT"))
	if raw == "" {
		return defaultHookTimeout
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return defaultHookTimeout
}

func (r *Runner) cmdHook(ctx context.Context, args []string) (retErr error) {
	failOpen, args := parseHookFlags(args)
	if len(args) == 0 {
		return aperr.New("HOOK_MISSING_EVENT", "hook event name is required", "arboveil hook <session-start|worktree-remove|post-checkout>")
	}
	event := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	nativeHost := ""
	harness := event
	if event == "session-start" && len(rest) == 1 {
		switch strings.ToLower(strings.TrimSpace(rest[0])) {
		case "gemini", "codex", "claude", "antigravity":
			nativeHost = strings.ToLower(strings.TrimSpace(rest[0]))
			harness = nativeHost
		}
	} else if event == "post-checkout" {
		harness = "git"
	}

	var repoRoot string
	if wt, err := gitwt.Detect(r.Cwd); err == nil {
		repoRoot = wt.MainRepoPath
	}

	arbVer := versionString()
	gitVer := gitwt.GitVersion()

	handleErr := func(err error) error {
		ae := aperr.From(err)
		cleanMsg := r.Masker.Scrub(ae.Reason)
		// Detached setup continues in the daemon after the hook wait elapses;
		// do not trip the circuit breaker for a client-wait timeout on setup.
		record := !(ae.Code == "HOOK_TIMEOUT" && (event == "session-start" || event == "post-checkout"))
		if record {
			health.RecordFailure(r.HomeDir, repoRoot, harness, ae.Code, cleanMsg, arbVer, gitVer, r.Masker)
		}
		// Safety guards (fallback_safe: false) never fail open, even when --fail-open is enabled.
		if !HookShouldFailOpen(ae.Code, failOpen) {
			return ae
		}
		r.emitHookFallback(event, nativeHost, aperr.Code(ae.Code), cleanMsg, true)
		return nil
	}

	defer func() {
		if rec := recover(); rec != nil {
			retErr = handleErr(aperr.New("HOOK_PANIC", fmt.Sprintf("hook panicked: %v", rec), "arboveil doctor --json"))
		}
	}()

	// Check env kill switch and manual bypass before doing work.
	if eff := health.CheckBypass(r.HomeDir, repoRoot); eff.Bypassed {
		r.emitHookFallback(event, nativeHost, "BYPASSED", eff.Reason, false)
		return nil
	}

	timeout := hookTimeout()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Never let the circuit breaker short-circuit worktree-remove cleanup.
	breakerOpen := false
	var breakerState health.BreakerState
	if event != "worktree-remove" {
		breakerOpen, breakerState, _ = health.CheckBreaker(r.HomeDir, repoRoot, harness, arbVer, gitVer)
	}

	var payload hookPayload
	payloadRead := false
	readPayload := func() {
		if payloadRead {
			return
		}
		payloadRead = true
		if event == "session-start" || event == "worktree-remove" {
			readLimit := timeout
			if readLimit > 2*time.Second {
				readLimit = 2 * time.Second
			}
			payload = readHookPayloadWithTimeout(r.Stdin, r.IsTTY, readLimit, nativeHost)
		}
	}

	if breakerOpen {
		// If a harness update fixed a drifted payload, re-validate stdin and close the breaker automatically.
		if breakerState.Code == "HOOK_PAYLOAD_DRIFT" && event == "session-start" {
			readPayload()
			if !payload.TimedOut && !payload.Invalid {
				health.ResetBreaker(r.HomeDir, repoRoot, harness, "valid payload received")
				breakerOpen = false
			}
		}
		if breakerOpen {
			reason := fmt.Sprintf("circuit breaker open (%s)", breakerState.Code)
			if breakerState.Reason != "" {
				reason = fmt.Sprintf("circuit breaker open (%s): %s", breakerState.Code, breakerState.Reason)
			}
			r.emitHookFallback(event, nativeHost, "BREAKER_OPEN", reason, false)
			return nil
		}
	}

	readPayload()

	if payload.TimedOut {
		return handleErr(aperr.New("HOOK_STDIN_TIMEOUT", "hook stdin read timed out", "arboveil doctor --json"))
	}
	if payload.Invalid {
		reason := payload.DriftReason
		if reason == "" {
			reason = "hook stdin JSON did not match expected schema"
		}
		var code aperr.Code = "HOOK_PAYLOAD_INVALID"
		if payload.Drift {
			code = "HOOK_PAYLOAD_DRIFT"
		}
		return handleErr(aperr.New(code, reason, "arboveil doctor --json"))
	}

	if event == "session-start" && len(rest) > 0 {
		if len(rest) != 1 {
			return handleErr(aperr.New("INVALID_FLAG", "expected one startup host", "arboveil help"))
		}
		if err := r.runWithHookTimeout(runCtx, func() error {
			return r.nativeStartup(runCtx, rest[0], payload)
		}); err != nil {
			return handleErr(err)
		}
		health.RecordSuccess(r.HomeDir, repoRoot, harness)
		return nil
	}

	var err error
	switch event {
	case "session-start":
		if payload.Data != nil {
			if !payload.trusted() || payload.Cwd == "" || payload.Event != "" && payload.Event != "SessionStart" || payload.Source != "" && payload.Source != "startup" || !sameCheckout(r.Cwd, payload.Cwd) || payload.WorktreePath != "" && !sameCheckout(payload.Cwd, payload.WorktreePath) {
				r.emitHookSkipped(event, "ambiguous startup")
				return nil
			}
		}
		err = r.runWithHookTimeout(runCtx, func() error {
			return r.hookHydrate(runCtx, event, payload)
		})
	case "post-checkout":
		// Git invokes: post-checkout <prev-head> <new-head> <flag> where flag=0 is a file checkout.
		if len(rest) >= 3 && rest[2] == "0" {
			r.emitHookSkipped(event, "file checkout")
			return nil
		}
		err = r.runWithHookTimeout(runCtx, func() error {
			return r.hookHydrate(runCtx, event, payload)
		})
	case "worktree-remove":
		err = r.runWithHookTimeout(runCtx, func() error {
			return r.hookWorktreeRemove(runCtx, rest, payload)
		})
	default:
		err = aperr.New("HOOK_UNKNOWN_EVENT", fmt.Sprintf("unknown hook event %q", event), "arboveil hook <session-start|worktree-remove|post-checkout>")
	}
	if err != nil {
		return handleErr(err)
	}
	health.RecordSuccess(r.HomeDir, repoRoot, harness)
	return nil
}

func HookShouldFailOpen(code string, failOpen bool) bool {
	return failOpen && aperr.Classify(code).FallbackSafe
}

func (r *Runner) runWithHookTimeout(ctx context.Context, fn func() error) error {
	ch := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				ch <- aperr.New("HOOK_PANIC", fmt.Sprintf("hook panicked: %v", rec), "arboveil doctor --json")
			}
		}()
		ch <- fn()
	}()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return aperr.New("HOOK_TIMEOUT", fmt.Sprintf("hook exceeded timeout (%s)", hookTimeout()), "arboveil doctor --json")
	}
}

func (r *Runner) emitHookFallback(event, nativeHost string, code aperr.Code, reason string, warnStderr bool) {
	cleanReason := r.Masker.Scrub(reason)
	if len(cleanReason) > 240 {
		cleanReason = cleanReason[:240] + "..."
	}
	if warnStderr {
		suffix := "mode=harness_default"
		if code == "HOOK_TIMEOUT" && (event == "session-start" || event == "post-checkout") {
			suffix = "setup continues in the background; mode=harness_default"
		}
		fmt.Fprintf(r.Stderr, "arboveil: hook %s failed open [%s]: %s (%s)\n", event, code, cleanReason, suffix)
	}
	if nativeHost != "" {
		msg := fmt.Sprintf("arboveil fallback [%s]: %s; using harness default workflow", code, cleanReason)
		if code == "HOOK_TIMEOUT" && (event == "session-start" || event == "post-checkout") {
			msg = fmt.Sprintf("arboveil fallback [%s]: %s; setup continues in the background", code, cleanReason)
		}
		switch nativeHost {
		case "claude", "codex":
			r.emitJSON(map[string]any{
				"hookSpecificOutput": map[string]any{
					"hookEventName":     "SessionStart",
					"additionalContext": msg,
				},
			})
		case "gemini":
			r.emitJSON(map[string]any{
				"systemMessage": msg,
			})
		case "antigravity":
			fmt.Fprintln(r.Stdout, "{}")
		}
		return
	}
	if r.JSONOut {
		payload := map[string]any{
			"ok":       true,
			"bypassed": true,
			"mode":     "harness_default",
			"reason":   cleanReason,
		}
		if event != "" {
			payload["event"] = event
		}
		if code != "" {
			payload["code"] = code
		}
		r.emitJSON(payload)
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

	out, err := r.performHydrateAt(ctx, targetCwd, daemon.HydrateOptions{Detach: true})
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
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

	if ctx.Err() != nil {
		return nil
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
// Invalid JSON, truncated pipes and duplicate keys report HOOK_PAYLOAD_INVALID (not 1-strike drift),
// while valid JSON with missing, wrong-typed or case-drifted expected keys reports HOOK_PAYLOAD_DRIFT.
func readHookPayloadWithTimeout(stdin io.Reader, isTTY bool, timeout time.Duration, nativeHost string) hookPayload {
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
	var raw []byte
	select {
	case raw = <-ch:
	case <-time.After(timeout):
		return hookPayload{TimedOut: true}
	}
	if raw == nil || len(raw) > limit {
		return hookPayload{Invalid: true, Drift: false, DriftReason: "hook stdin exceeded size limit or failed to read"}
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return hookPayload{}
	}
	m, ok := onboarding.DecodeObject(raw)
	if !ok {
		return hookPayload{Invalid: true, Drift: false, DriftReason: "hook stdin is not a valid JSON object"}
	}
	p := hookPayload{Data: m}
	fields := map[string]*string{"cwd": &p.Cwd, "worktree_path": &p.WorktreePath, "hook_event_name": &p.Event, "session_id": &p.ID, "source": &p.Source}
	for name, dest := range fields {
		for key := range m {
			if key != name && strings.EqualFold(key, name) {
				return hookPayload{Invalid: true, Drift: true, DriftReason: fmt.Sprintf("hook payload key casing drifted for %q (got %q)", name, key)}
			}
		}
		if val, set := m[name]; set {
			s, ok := val.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return hookPayload{Invalid: true, Drift: true, DriftReason: fmt.Sprintf("hook payload field %q must be a non-empty string", name)}
			}
			*dest = s
		}
	}
	// Detect missing expected path keys on non-empty payloads.
	if nativeHost == "antigravity" {
		if _, hasWS := m["workspacePaths"]; !hasWS && p.Cwd == "" {
			return hookPayload{Invalid: true, Drift: true, DriftReason: "antigravity hook payload missing workspacePaths and cwd"}
		}
	} else if p.Cwd == "" && p.WorktreePath == "" {
		return hookPayload{Invalid: true, Drift: true, DriftReason: "hook payload missing expected path key (cwd or worktree_path)"}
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
	emitQuiet := func() {
		if ctx.Err() != nil {
			return
		}
		if host == "gemini" || host == "antigravity" {
			fmt.Fprintln(r.Stdout, "{}")
		}
	}
	if p.Invalid || !filepath.IsAbs(p.Cwd) || r.CfgPath != "" || os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		emitQuiet()
		return nil
	}
	if !p.trusted() {
		emitQuiet()
		return nil
	}
	if host == "antigravity" {
		paths, _ := p.Data["workspacePaths"].([]any)
		if len(paths) != 1 || p.Data["hookEventName"] != "SessionStart" || p.Event != "" || p.ID != "" || p.Source != "" {
			emitQuiet()
			return nil
		}
		root, _ := paths[0].(string)
		p.ID, _ = p.Data["conversationId"].(string)
		if !sameCheckout(p.Cwd, root) || (r.cwdExplicit && !sameCheckout(r.Cwd, p.Cwd)) {
			emitQuiet()
			return nil
		}
		if id, set := p.Data["rootConversationId"]; set && id != p.ID {
			emitQuiet()
			return nil
		}
	} else if p.Event != "SessionStart" || p.Source != "startup" || !sameCheckout(r.Cwd, p.Cwd) || p.Data["workspacePaths"] != nil || p.Data["hookEventName"] != nil {
		emitQuiet()
		return nil
	}
	if strings.TrimSpace(p.ID) == "" || p.WorktreePath != "" && !sameCheckout(p.Cwd, p.WorktreePath) {
		emitQuiet()
		return nil
	}
	wt, err := gitwt.Detect(p.Cwd)
	if err != nil || !registered(wt) {
		emitQuiet()
		return nil
	}
	home := gitwt.NormalizePath(r.HomeDir)
	cfg, path := onboarding.ApprovedStartup(wt, home, host)
	if cfg == nil {
		emitQuiet()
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
		emitQuiet()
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
		_, err = daemon.Hydrate(ctx, home, wt, cfg, path, daemon.HydrateOptions{Detach: true})
	}
	if err != nil {
		return aperr.Wrap(err, "STARTUP_FAILED", "startup hydration failed; check the worktree explicitly", "arboveil doctor")
	}
	emitQuiet()
	return nil
}
