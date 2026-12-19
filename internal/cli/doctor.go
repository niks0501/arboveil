package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/onboarding"
	"github.com/niks0501/arboveil/internal/redact"
)

func (r *Runner) cmdDoctor(ctx context.Context, args []string) error {
	type checkItem struct {
		Name    string `json:"name"`
		Status  string `json:"status"` // "ok" | "warn" | "fail"
		Message string `json:"message"`
		Fix     string `json:"fix_command,omitempty"`
	}
	var checks []checkItem
	hasFail := false

	wt, wtErr := gitwt.Detect(r.Cwd)
	if wtErr != nil {
		hasFail = true
		checks = append(checks, checkItem{Name: "git_worktree", Status: "fail", Message: wtErr.Error(), Fix: "run inside a git repository"})
	} else {
		checks = append(checks, checkItem{Name: "git_worktree", Status: "ok", Message: fmt.Sprintf("detected worktree %s (branch %s)", wt.Slug, wt.Branch)})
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
	if _, health, err := daemon.Connect(r.HomeDir); err == nil {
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
	ips, e := net.DefaultResolver.LookupIPAddr(lookup, "arboveil-probe.localhost")
	cancel()
	if len(ips) == 0 {
		e = errors.New("unresolved")
	}
	for _, ip := range ips {
		if !ip.IP.IsLoopback() {
			e = errors.New("not loopback")
		}
	}
	check("wildcard_localhost", e, true, "wildcard resolves to loopback", "use a browser with localhost support or configure wildcard DNS")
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
				checks = append(checks, checkItem{
					Name:    "live_keys",
					Status:  "warn",
					Message: fmt.Sprintf("detected %d live-looking credential(s) in .env files", len(liveWarnings)),
					Fix:     "keep [guard] block_live_keys = true or replace with test keys",
				})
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
