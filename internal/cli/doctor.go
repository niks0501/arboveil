package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
	"github.com/niks0501/arboveil/internal/onboarding"
	"github.com/niks0501/arboveil/internal/redact"
)

func boolPtr(v bool) *bool { return &v }

type checkItem struct {
	Name            string `json:"name"`
	Status          string `json:"status"` // "ok" | "warn" | "fail"
	Message         string `json:"message"`
	Fix             string `json:"fix_command,omitempty"`
	Category        string `json:"category,omitempty"`
	FallbackSafe    *bool  `json:"fallback_safe,omitempty"`
	RecommendedMode string `json:"recommended_mode,omitempty"`
	FallbackHint    string `json:"fallback_hint,omitempty"`
}

func (r *Runner) cmdDoctor(ctx context.Context, args []string) error {
	attachClass := func(item *checkItem, code aperr.Code) {
		cls := aperr.Classify(string(code))
		item.Category = cls.Category
		item.FallbackSafe = boolPtr(cls.FallbackSafe)
		item.RecommendedMode = cls.RecommendedMode
		item.FallbackHint = r.Masker.Scrub(cls.FallbackHint)
	}
	var checks []checkItem
	hasFail := false

	var verifiedRoot string
	wt, wtErr := gitwt.Detect(r.Cwd)
	if wtErr != nil {
		hasFail = true
		item := checkItem{Name: "git_worktree", Status: "fail", Message: wtErr.Error(), Fix: "run inside a git repository"}
		attachClass(&item, "NOT_A_GIT_REPO")
		checks = append(checks, item)
	} else {
		checks = append(checks, checkItem{Name: "git_worktree", Status: "ok", Message: fmt.Sprintf("detected worktree %s (branch %s)", wt.Slug, wt.Branch)})
		// Active probe: compare direct filesystem fast-path vs git CLI.
		fast, fastErr := gitwt.DetectFast(r.Cwd)
		cliInfo, cliErr := gitwt.DetectCLI(r.Cwd)
		switch {
		case cliErr != nil:
			item := checkItem{Name: "git_cli_agreement", Status: "warn", Message: "git CLI unavailable or failed: " + r.Masker.Scrub(cliErr.Error()), Fix: "check git installation"}
			attachClass(&item, "GIT_CONTRACT_DRIFT")
			checks = append(checks, item)
		case fastErr != nil:
			verifiedRoot = wt.WorktreePath
			item := checkItem{Name: "git_cli_agreement", Status: "warn", Message: "fast-path metadata fell back to git CLI: " + r.Masker.Scrub(fastErr.Error()), Fix: "using git CLI fallback automatically"}
			attachClass(&item, "GIT_CONTRACT_DRIFT")
			checks = append(checks, item)
		case !gitwt.PathEqual(fast.WorktreePath, cliInfo.WorktreePath) || !gitwt.PathEqual(fast.GitCommonDir, cliInfo.GitCommonDir) || fast.Branch != cliInfo.Branch:
			item := checkItem{Name: "git_cli_agreement", Status: "warn", Message: fmt.Sprintf("fast-path (%s) disagreed with git CLI (%s)", fast.Branch, cliInfo.Branch), Fix: "using git CLI fallback automatically"}
			attachClass(&item, "GIT_CONTRACT_DRIFT")
			checks = append(checks, item)
		default:
			verifiedRoot = wt.WorktreePath
			checks = append(checks, checkItem{Name: "git_cli_agreement", Status: "ok", Message: "git fast-path and CLI agree"})
		}
	}

	var cfg *config.Config
	if wt != nil {
		var cfgErr error
		var cfgPath string
		cfg, cfgPath, cfgErr = config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
		if cfgErr != nil {
			hasFail = true
			checks = append(checks, checkItem{Name: "config", Status: "fail", Message: cfgErr.Error(), Fix: "arboveil init --defaults --json"})
		} else {
			checks = append(checks, checkItem{Name: "config", Status: "ok", Message: fmt.Sprintf("valid schema v%d at %s", cfg.Version, cfgPath)})
		}
	}

	if e := daemon.CheckState(ctx, r.HomeDir); e != nil {
		hasFail = true
		checks = append(checks, checkItem{Name: "state_db", Status: "fail", Message: e.Error()})
	} else {
		checks = append(checks, checkItem{Name: "state_db", Status: "ok", Message: "state absent or readable in WAL mode"})
	}
	// Check daemon / proxy port
	proxyPort := config.DefaultProxyPort
	if cfg != nil {
		proxyPort = cfg.Proxy.Port
	}
	port, portErr := config.MachinePort(r.HomeDir, proxyPort)
	if portErr != nil {
		hasFail = true
		checks = append(checks, checkItem{Name: "machine_config", Status: "fail", Message: portErr.Error()})
	} else {
		proxyPort = port
	}
	servingPort := 0
	if _, health, err := daemon.Connect(r.HomeDir); err == nil {
		servingPort = health.ProxyPort
		checks = append(checks, checkItem{Name: "daemon_proxy", Status: "ok", Message: fmt.Sprintf("daemon pid %d serving *.localhost on :%d", health.PID, health.ProxyPort)})
	} else {
		ln, lerr := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", proxyPort))
		if lerr != nil {
			hasFail = true
			checks = append(checks, checkItem{Name: "daemon_proxy", Status: "fail", Message: fmt.Sprintf("proxy port :%d is occupied by another process", proxyPort), Fix: "set ARBOVEIL_PROXY_PORT"})
		} else {
			_ = ln.Close()
			checks = append(checks, checkItem{Name: "daemon_proxy", Status: "ok", Message: fmt.Sprintf("proxy port :%d is free for on-demand daemon", proxyPort)})
		}
	}

	// Check filesystem & junction capability
	fsName := deps.DetectFilesystem(r.Cwd)
	checks = append(checks, checkItem{Name: "filesystem_deps", Status: "ok", Message: fmt.Sprintf("volume filesystem=%s (safe dependency engine ready)", fsName)})

	check := func(name string, err error, warning bool, message, fix string) {
		item := checkItem{Name: name, Status: "ok", Message: message}
		if err != nil {
			item.Status = "warn"
			if !warning {
				hasFail = true
				item.Status = "fail"
			}
			item.Message = r.Masker.Scrub(err.Error())
			item.Fix = fix
		}
		checks = append(checks, item)
	}
	if wt != nil {
		check("junction", checkJunction(wt.WorktreePath), false, "linked writes reached the scratch target", "check filesystem permissions")
		check("hook_json", checkHooks(wt.WorktreePath), false, "no invalid Claude settings", "repair .claude/settings.json")
	}
	if cfg != nil && cfg.Database.Mode != "none" {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		e := db.Ping(probe, db.Options{MainRepoRoot: wt.MainRepoPath, Project: cfg.Project, Config: cfg.Database, MainEnv: envfile.Load(wt.MainRepoPath, cfg.Env.Files, r.Masker)})
		cancel()
		check("database", e, errors.Is(e, os.ErrNotExist) && cfg.Database.GoldenPath == "", "database responded", "check database connection or golden file")
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	e := probeLocalhost(lookup, net.DefaultResolver.LookupIPAddr, loopbackReach(servingPort, proxyPort))
	cancel()
	check("wildcard_localhost", e, true, "wildcard resolves to loopback", "use a browser with localhost support, configure wildcard DNS, or free the proxy port on 127.0.0.1 and ::1")
	// Check live-key warnings (all values strictly masked!)
	var liveWarnings []redact.LiveKeyFinding
	if wt != nil {
		for _, h := range onboarding.StartupStatus(wt, r.HomeDir) {
			status := "ok"
			fix := ""
			where := "Current checkout"
			if h.Scope == "main" {
				where = "Main checkout"
			}
			msg := fmt.Sprintf("%s %s: %s, local approval=%t; host loading unknown. %s", where, h.Path, h.State, h.Approved, h.Trust)
			if h.State == "invalid" || h.State == "unsafe" {
				status = "fail"
				hasFail = true
			} else if !h.Approved && h.State != "missing" {
				status = "warn"
			} else if h.Host == "codex" && h.State == "missing" && onboarding.IgnoredLinkedCodexHook(wt) {
				status = "warn"
				fix = "arboveil integrate --startup codex"
				msg = fmt.Sprintf("%s %s: %s, local approval=%t; linked worktree %s is ignored by Codex. %s", where, h.Path, h.State, h.Approved, h.Path, h.Trust)
			} else if h.Host == "codex" && h.State == "configured" && onboarding.MissingLinkedCodexDir(wt) {
				status = "warn"
				fix = "arboveil integrate --startup codex"
				msg = fmt.Sprintf("%s %s: %s, local approval=%t; linked worktree .codex directory is missing so Codex may skip the project hook layer. %s", where, h.Path, h.State, h.Approved, h.Trust)
			}
			checks = append(checks, checkItem{Name: "startup_" + h.Host, Status: status, Message: msg, Fix: fix})
		}
		if rep, err := onboarding.Inspect(wt.MainRepoPath, r.Masker); err == nil {
			liveWarnings = rep.LiveKeyWarnings
			if len(liveWarnings) > 0 {
				item := checkItem{
					Name:    "live_keys",
					Status:  "warn",
					Message: fmt.Sprintf("detected %d live-looking credential(s) in .env files", len(liveWarnings)),
					Fix:     "keep [guard] block_live_keys = true or replace with test keys",
				}
				attachClass(&item, "LIVE_KEY_BLOCKED")
				checks = append(checks, item)
			} else {
				checks = append(checks, checkItem{Name: "live_keys", Status: "ok", Message: "no live production keys detected in .env files"})
			}
			for _, path := range slices.Sorted(maps.Keys(rep.SkillStates)) {
				state := rep.SkillStates[path]
				if state != "missing" && state != "current" {
					checks = append(checks, checkItem{Name: "project_skill", Status: "warn", Message: path + ": " + state, Fix: "review the main checkout skill"})
				}
			}
			if len(rep.DetectedHarnesses) > 0 {
				checks = append(checks, checkItem{Name: "harnesses", Status: "ok", Message: "main checkout files detected (not agent loading): " + strings.Join(rep.DetectedHarnesses, ", ")})
			} else {
				checks = append(checks, checkItem{Name: "harnesses", Status: "warn", Message: "no Arboveil integration detected in the main checkout", Fix: "arboveil integrate --json"})
			}
		}

		// Active probe: detected package-manager binaries and version flags.
		if msg, warn := probePackageManagers(ctx, wt.MainRepoPath); msg != "" {
			item := checkItem{Name: "package_managers", Status: "ok", Message: msg}
			if warn {
				item.Status = "warn"
				item.Fix = "install missing package manager or check version compatibility"
				attachClass(&item, "DEP_TIER1_DRIFT")
			}
			checks = append(checks, item)
		}

		// Active probe: configured service executables on PATH or local bin dirs.
		if cfg != nil && len(cfg.Services) > 0 {
			msg, missing := probeServiceBinaries(wt.MainRepoPath, cfg)
			item := checkItem{Name: "service_binaries", Status: "ok", Message: msg}
			if missing {
				item.Status = "warn"
				item.Fix = "ensure configured service binaries are installed and on PATH"
				attachClass(&item, "SERVICE_NOT_READY")
			}
			checks = append(checks, item)
		}

		// Active probe: managed hook files and arboveil binary presence on PATH.
		hookMsg, hookWarn := probeManagedHooks(wt.MainRepoPath)
		item := checkItem{Name: "managed_hooks", Status: "ok", Message: hookMsg}
		if hookWarn {
			item.Status = "warn"
			item.Fix = "ensure arboveil is on PATH or run arboveil integrate --json"
			attachClass(&item, "HOOK_PAYLOAD_DRIFT")
		}
		checks = append(checks, item)

		if cfg != nil {
			checks = append(checks, copyFileChecks(ctx, wt.MainRepoPath, cfg)...)
			checks = append(checks, linkIgnoreChecks(ctx, wt.WorktreePath, cfg)...)
		}
	}

	// Active probe: local bypass and health/breaker history.
	repoRoot := ""
	if wt != nil {
		repoRoot = wt.MainRepoPath
	}
	eff := health.CheckBypass(r.HomeDir, repoRoot)
	h := health.LoadHealth(r.HomeDir)
	openCount := 0
	for _, st := range h.Breakers {
		if st.Open && (repoRoot == "" || st.Repo == health.RepoKey(repoRoot)) {
			openCount++
		}
	}
	healthItem := checkItem{
		Name:    "health_history",
		Status:  "ok",
		Message: fmt.Sprintf("breaker_mode=%s bypassed=%t open_breakers=%d recorded_failures=%d", h.BreakerMode, eff.Bypassed, openCount, len(h.Failures)),
	}
	if eff.Bypassed || openCount > 0 {
		healthItem.Status = "warn"
		healthItem.Fix = "arboveil bypass off --json"
		attachClass(&healthItem, "BREAKER_OPEN")
	}
	checks = append(checks, healthItem)

	// Passing doctor resets open breakers for this repo.
	if !hasFail && repoRoot != "" && openCount > 0 {
		health.ResetRepoBreakers(r.HomeDir, repoRoot, "doctor passed")
	}

	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--parallel" {
			checks = append(checks, parallelChecks(cfg, verifiedRoot)...)
			checks = append(checks, migrationChecks(ctx, verifiedRoot)...)
			break
		}
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":                !hasFail,
			"checks":            checks,
			"live_key_warnings": liveWarnings,
		})
		if hasFail {
			return silentExitError{code: 1}
		}
		return nil
	}
	for _, c := range checks {
		fmt.Fprintf(r.Stdout, "[%-4s] %-16s %s\n", strings.ToUpper(c.Status), c.Name, c.Message)
	}
	if hasFail {
		return silentExitError{code: 1}
	}
	return nil
}

func probePackageManagers(ctx context.Context, repoRoot string) (string, bool) {
	lockTools := []struct {
		lock string
		tool string
	}{
		{"pnpm-lock.yaml", "pnpm"},
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
		{"yarn.lock", "yarn"},
		{"package-lock.json", "npm"},
		{"uv.lock", "uv"},
		{"composer.lock", "composer"},
	}
	seen := map[string]bool{}
	var okList, warnList []string
	for _, lt := range lockTools {
		if seen[lt.tool] {
			continue
		}
		if _, err := os.Stat(filepath.Join(repoRoot, lt.lock)); err != nil {
			continue
		}
		seen[lt.tool] = true
		bin, err := exec.LookPath(lt.tool)
		if err != nil {
			warnList = append(warnList, lt.tool+":missing")
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		cmd := exec.CommandContext(pctx, bin, "--version")
		cmd.Dir = os.TempDir()
		out, cerr := cmd.CombinedOutput()
		cancel()
		if cerr != nil {
			warnList = append(warnList, lt.tool+":probe-failed")
			continue
		}
		ver := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		if len(ver) > 24 {
			ver = ver[:24]
		}
		okList = append(okList, lt.tool+"="+ver)
	}
	if len(okList) == 0 && len(warnList) == 0 {
		return "no lockfiles detected", false
	}
	parts := append(okList, warnList...)
	return strings.Join(parts, ", "), len(warnList) > 0
}

func probeServiceBinaries(repoRoot string, cfg *config.Config) (string, bool) {
	localBins := []string{
		filepath.Join(repoRoot, "node_modules", ".bin"),
		filepath.Join(repoRoot, "vendor", "bin"),
		filepath.Join(repoRoot, ".venv", "bin"),
		filepath.Join(repoRoot, ".venv", "Scripts"),
	}
	var found, missing []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		fields := strings.Fields(cfg.Services[name].Cmd)
		if len(fields) == 0 {
			continue
		}
		exe := fields[0]
		if _, err := exec.LookPath(exe); err == nil {
			found = append(found, name+":"+exe)
			continue
		}
		localFound := false
		for _, dir := range localBins {
			cands := []string{filepath.Join(dir, exe)}
			if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(exe), ".exe") {
				cands = append(cands, filepath.Join(dir, exe+".cmd"), filepath.Join(dir, exe+".exe"))
			}
			for _, cand := range cands {
				if _, err := os.Stat(cand); err == nil {
					localFound = true
					break
				}
			}
			if localFound {
				break
			}
		}
		if localFound {
			found = append(found, name+":"+exe+"(local)")
		} else {
			missing = append(missing, name+":"+exe+"(missing)")
		}
	}
	if len(found) == 0 && len(missing) == 0 {
		return "no service commands configured", false
	}
	return strings.Join(append(found, missing...), ", "), len(missing) > 0
}

func probeManagedHooks(repoRoot string) (string, bool) {
	_, binErr := exec.LookPath("arboveil")
	candidates := []string{
		filepath.Join(".git", "hooks", "post-checkout"),
		filepath.Join(".claude", "settings.json"),
		filepath.Join(".codex", "hooks.json"),
		filepath.Join(".gemini", "settings.json"),
		filepath.Join(".agents", "hooks.json"),
	}
	var present []string
	for _, rel := range candidates {
		if _, err := os.Stat(filepath.Join(repoRoot, rel)); err == nil {
			present = append(present, filepath.ToSlash(rel))
		}
	}
	if len(present) == 0 {
		if binErr != nil {
			return "arboveil not on PATH; no managed hook files found", false
		}
		return "arboveil on PATH; no managed hook files found", false
	}
	if binErr != nil {
		return "arboveil not on PATH with hooks present: " + strings.Join(present, ", "), true
	}
	return "arboveil on PATH; hooks present: " + strings.Join(present, ", "), false
}

func checkJunction(root string) error {
	dir, e := os.MkdirTemp(root, ".arboveil-probe-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	link, target := filepath.Join(dir, "link"), filepath.Join(dir, "target")
	if e = os.Mkdir(target, 0700); e != nil {
		return e
	}
	if e = deps.CreateJunction(link, target); e != nil {
		return e
	}
	defer deps.UnlinkJunctionSafe(link)
	if e = os.WriteFile(filepath.Join(link, "test"), []byte("probe"), 0600); e != nil {
		return e
	}
	_, e = os.Stat(filepath.Join(target, "test"))
	return e
}

func checkHooks(root string) error {
	for _, name := range []string{"settings.json", "settings.local.json"} {
		b, e := os.ReadFile(filepath.Join(root, ".claude", name))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		var doc struct {
			Hooks map[string][]struct {
				Hooks []map[string]any `json:"hooks"`
			} `json:"hooks"`
		}
		if e = json.Unmarshal(b, &doc); e != nil {
			return e
		}
	}
	return nil
}
