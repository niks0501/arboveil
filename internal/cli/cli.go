package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/onboarding"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/shell"
	"github.com/niks0501/arboveil/internal/state"
	"github.com/niks0501/arboveil/internal/supervisor"
)

const Version = "0.1.0"

// Runner executes arboveil CLI commands with strict stdout JSON / stderr log separation.
type Runner struct {
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	IsTTY   bool
	Masker  *redact.Masker
	JSONOut bool
	Cwd     string
	HomeDir string
	CfgPath string
}

// NewRunner constructs a default CLI runner wired to OS stdio and auto-detected TTY state.
func NewRunner() *Runner {
	return &Runner{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		IsTTY:  detectTTY(),
		Masker: redact.NewMasker(),
	}
}

func detectTTY() bool {
	if strings.EqualFold(os.Getenv("CI"), "true") || os.Getenv("CI") == "1" {
		return false
	}
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// silentExitError signals Runner.Run to exit with code without emitting a duplicate error document
// when the subcommand has already written its complete JSON response to stdout.
type silentExitError struct {
	code int
}

func (e silentExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Run parses global flags and dispatches the subcommand, returning the process exit code.
func (r *Runner) Run(args []string) int {
	sub, rest, err := r.extractGlobalFlags(args)
	if err != nil {
		return r.emitError(err)
	}
	if sub == "" || sub == "help" || sub == "-h" || sub == "--help" {
		r.printUsage()
		return 0
	}
	if sub == "version" || sub == "--version" || sub == "-v" {
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "version": Version, "goos": runtime.GOOS, "goarch": runtime.GOARCH})
		} else {
			fmt.Fprintf(r.Stdout, "arboveil %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
		}
		return 0
	}

	if r.Cwd == "" {
		r.Cwd, _ = os.Getwd()
	}
	if r.HomeDir == "" {
		h, herr := config.DefaultHome()
		if herr != nil {
			return r.emitError(herr)
		}
		r.HomeDir = h
	}

	ctx := context.Background()
	var cmdErr error
	switch sub {
	case "inspect":
		cmdErr = r.cmdInspect(rest)
	case "init":
		cmdErr = r.cmdInit(rest)
	case "integrate":
		cmdErr = r.cmdIntegrate(rest)
	case "hydrate":
		cmdErr = r.cmdHydrate(ctx, rest)
	case "up":
		cmdErr = r.cmdUp(ctx, rest)
	case "down":
		cmdErr = r.cmdDown(ctx, rest)
	case "exec":
		cmdErr = r.cmdExec(ctx, rest)
	case "logs":
		cmdErr = r.cmdLogs(ctx, rest)
	case "trace":
		cmdErr = r.cmdTrace(ctx, rest)
	case "inbox":
		cmdErr = r.cmdInbox(ctx, rest)
	case "db":
		cmdErr = r.cmdDB(ctx, rest)
	case "ls":
		cmdErr = r.cmdLS(ctx, rest)
	case "doctor":
		cmdErr = r.cmdDoctor(ctx, rest)
	case "clean":
		cmdErr = r.cmdClean(ctx, rest)
	case "daemon":
		cmdErr = r.cmdDaemon(ctx, rest)
	default:
		cmdErr = aperr.New("UNKNOWN_COMMAND", fmt.Sprintf("unknown command %q", sub), "arboveil --help")
	}

	if cmdErr != nil {
		var se silentExitError
		if errors.As(cmdErr, &se) {
			return se.code
		}
		return r.emitError(cmdErr)
	}
	return 0
}

// extractGlobalFlags pulls --json, --cwd, --home, --config whether placed before or after the subcommand,
// stopping before `--` so `arboveil exec -- <cmd>` never swallows child flags.
func (r *Runner) extractGlobalFlags(args []string) (string, []string, error) {
	var sub string
	var rest []string
	afterDoubleDash := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		if afterDoubleDash {
			rest = append(rest, a)
			continue
		}
		if a == "--" {
			afterDoubleDash = true
			rest = append(rest, a)
			continue
		}
		switch {
		case a == "--json":
			r.JSONOut = true
		case a == "--cwd":
			if i+1 >= len(args) {
				return "", nil, aperr.New("INVALID_FLAG", "--cwd requires a path argument", "arboveil --cwd <path> ...")
			}
			i++
			r.Cwd = args[i]
		case strings.HasPrefix(a, "--cwd="):
			r.Cwd = strings.TrimPrefix(a, "--cwd=")
		case a == "--home":
			if i+1 >= len(args) {
				return "", nil, aperr.New("INVALID_FLAG", "--home requires a path argument", "arboveil --home <path> ...")
			}
			i++
			r.HomeDir = args[i]
		case strings.HasPrefix(a, "--home="):
			r.HomeDir = strings.TrimPrefix(a, "--home=")
		case a == "--config":
			if i+1 >= len(args) {
				return "", nil, aperr.New("INVALID_FLAG", "--config requires a path argument", "arboveil --config <path> ...")
			}
			i++
			r.CfgPath = args[i]
		case strings.HasPrefix(a, "--config="):
			r.CfgPath = strings.TrimPrefix(a, "--config=")
		default:
			if sub == "" && !strings.HasPrefix(a, "-") {
				sub = a
			} else if sub == "" && (a == "-h" || a == "--help" || a == "-v" || a == "--version") {
				sub = a
			} else {
				rest = append(rest, a)
			}
		}
	}
	return sub, rest, nil
}

func (r *Runner) emitJSON(v any) {
	b, err := r.Masker.MarshalIndentedJSON(v)
	if err != nil {
		fmt.Fprintf(r.Stdout, "{\"ok\":false,\"code\":\"JSON_ENCODE_ERROR\",\"reason\":%q}\n", err.Error())
		return
	}
	fmt.Fprintln(r.Stdout, string(b))
}

func (r *Runner) emitError(err error) int {
	ae := aperr.From(err)
	cleanReason := r.Masker.Scrub(ae.Reason)
	cleanFix := r.Masker.Scrub(ae.FixCommand)
	if r.JSONOut {
		payload := map[string]any{
			"ok":          false,
			"code":        ae.Code,
			"reason":      cleanReason,
			"fix_command": cleanFix,
		}
		if len(ae.Details) > 0 {
			payload["details"] = ae.Details
		}
		r.emitJSON(payload)
	} else {
		fmt.Fprintf(r.Stderr, "error [%s]: %s\n", ae.Code, cleanReason)
		if cleanFix != "" {
			fmt.Fprintf(r.Stderr, "fix: %s\n", cleanFix)
		}
	}
	return 1
}

func (r *Runner) logf(format string, args ...any) {
	msg := r.Masker.Scrub(fmt.Sprintf(format, args...))
	fmt.Fprintln(r.Stderr, msg)
}

func (r *Runner) printUsage() {
	usage := `arboveil — Isolated local runtime & verification plane for parallel git worktrees

Usage:
  arboveil <command> [flags]

Commands:
  inspect                Scan repository stacks, .env keys (masked), and onboarding questions
  init                   Generate arboveil.toml (--from-json <file|-> or --defaults)
  integrate              Generate .agents/skills/arboveil/SKILL.md and AGENTS.md agreement
  hydrate                Isolate .env, safe dependencies, DB clone, and mail/webhook sink
  up                     Hydrate, launch supervised services, wait for probes, print manifest
  down                   Stop supervised services for this worktree
  exec -- <cmd>          Run a command with this worktree's isolated environment
  logs [service]         Show scoped stdout/stderr logs for this worktree
  trace [--errors]       Show Proxy Flight Recorder requests and correlated 5xx stderr
  inbox [--clear]        Show captured local SMTP emails and HTTP webhooks
  db reset               Restore this worktree's database from the golden template
  ls [--all]             List active worktrees, origins, services, DBs, and git status
  doctor                 Validate config, proxy, NTFS/CoW safety, live keys, and hooks
  clean                  Stop services, drop ephemeral DB, safely unlink junctions & lease
  daemon                 Manage the on-demand local daemon (status | stop | --foreground)

Global flags:
  --json                 Emit pure schema-valid JSON on stdout; logs go to stderr
  --cwd <path>           Run as if invoked in <path>
  --home <path>          Override state directory (default: ~/.arboveil or $ARBOVEIL_HOME)
  --config <path>        Explicit path to arboveil.toml
`
	fmt.Fprint(r.Stdout, usage)
}

// --- Commands ---

func (r *Runner) cmdInspect(args []string) error {
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	rep, err := onboarding.Inspect(wt.MainRepoPath, r.Masker)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":                  true,
			"project":             rep.Project,
			"repo_root":           rep.RepoRoot,
			"has_config":          rep.HasConfig,
			"stacks":              rep.Stacks,
			"package_managers":    rep.PackageManagers,
			"lockfiles":           rep.Lockfiles,
			"dep_paths":           rep.DepPaths,
			"env_files":           rep.EnvFiles,
			"live_key_warnings":   rep.LiveKeyWarnings,
			"detected_harnesses":  rep.DetectedHarnesses,
			"suggested_database":  rep.SuggestedDatabase,
			"suggested_services":  rep.SuggestedServices,
			"questions":           rep.Questions,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Project: %s (%s)\n", rep.Project, rep.RepoRoot)
	fmt.Fprintf(r.Stdout, "Stacks:  %s\n", strings.Join(rep.Stacks, ", "))
	fmt.Fprintf(r.Stdout, "DB mode: %s\n", rep.SuggestedDatabase)
	if len(rep.LiveKeyWarnings) > 0 {
		fmt.Fprintf(r.Stdout, "Live-key warnings: %d\n", len(rep.LiveKeyWarnings))
	}
	return nil
}

func (r *Runner) cmdInit(args []string) error {
	var fromJSON string
	var useDefaults bool
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--from-json":
			if i+1 >= len(args) {
				return aperr.New("INVALID_FLAG", "--from-json requires a file path or '-'", "arboveil init --from-json answers.json --json")
			}
			i++
			fromJSON = args[i]
		case strings.HasPrefix(args[i], "--from-json="):
			fromJSON = strings.TrimPrefix(args[i], "--from-json=")
		case args[i] == "--defaults":
			useDefaults = true
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}

	var spec *onboarding.InitSpec
	if fromJSON != "" {
		var raw []byte
		if fromJSON == "-" {
			raw, err = io.ReadAll(r.Stdin)
		} else {
			path := fromJSON
			if !filepath.IsAbs(path) {
				path = filepath.Join(r.Cwd, path)
			}
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return aperr.Wrap(err, "INIT_JSON_READ_FAILED", fmt.Sprintf("failed to read --from-json source: %v", err), "arboveil init --defaults --json")
		}
		spec, err = onboarding.ParseInitJSON(raw)
		if err != nil {
			return err
		}
	} else if !useDefaults {
		if !r.IsTTY || r.JSONOut {
			return aperr.New("NON_INTERACTIVE_INIT",
				"interactive init cannot prompt in non-TTY or --json mode",
				"arboveil inspect --json && arboveil init --from-json answers.json --json (or --defaults)")
		}
		// Interactive 3-question terminal prompt for humans.
		inspected, ierr := onboarding.Inspect(wt.MainRepoPath, r.Masker)
		if ierr != nil {
			return ierr
		}
		spec = &onboarding.InitSpec{}
		reader := bufio.NewReader(r.Stdin)
		for _, q := range inspected.Questions {
			fmt.Fprintf(r.Stderr, "%s [%s] (default: %s): ", q.Prompt, strings.Join(q.Options, "/"), q.Recommended)
			line, _ := reader.ReadString('\n')
			ans := strings.TrimSpace(line)
			if ans == "" {
				ans = q.Recommended
			}
			switch q.ID {
			case "database_mode":
				spec.DatabaseMode = ans
			case "deps_strategy":
				spec.DepsStrategy = ans
			case "env_policy":
				spec.DefaultPolicy = ans
			}
		}
	}

	cfg, cfgPath, giUpdated, err := onboarding.Init(wt.MainRepoPath, spec, r.Masker)
	if err != nil {
		return err
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":                true,
			"config_path":       cfgPath,
			"gitignore_updated": giUpdated,
			"config":            cfg,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Wrote %s\n", cfgPath)
	return nil
}

func (r *Runner) cmdIntegrate(args []string) error {
	var harnesses []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--harnesses" && i+1 < len(args) {
			i++
			harnesses = strings.Split(args[i], ",")
		} else if strings.HasPrefix(args[i], "--harnesses=") {
			harnesses = strings.Split(strings.TrimPrefix(args[i], "--harnesses="), ",")
		}
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	res, err := onboarding.Integrate(wt.MainRepoPath, harnesses)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":            true,
			"harnesses":     res.Harnesses,
			"files_written": res.FilesWritten,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Integrated harnesses (%s): %s\n", strings.Join(res.Harnesses, ", "), strings.Join(res.FilesWritten, ", "))
	return nil
}

type hydrateOutput struct {
	Worktree      *gitwt.Info             `json:"worktree"`
	Config        *config.Config          `json:"-"`
	ConfigPath    string                  `json:"config_path"`
	Record        *state.WorktreeRecord   `json:"record"`
	ProxyPort     int                     `json:"proxy_port"`
	Origin        string                  `json:"origin"`
	InboxURL      string                  `json:"inbox_url"`
	WebhookURL    string                  `json:"webhook_url"`
	SMTPPort      int                     `json:"smtp_port"`
	RedisDB       int                     `json:"redis_db"`
	StoragePath   string                  `json:"storage_path,omitempty"`
	Database      *db.Result              `json:"database"`
	Deps          *deps.ProvisionResult   `json:"deps"`
	EnvFiles      []*envfile.RewriteResult `json:"env_files"`
	DurationMS    int64                   `json:"duration_ms"`
	MergedEnv     map[string]string       `json:"-"`
	DaemonClient  *daemon.Client          `json:"-"`
}

func (r *Runner) performHydrate(ctx context.Context, freshDeps bool) (*hydrateOutput, error) {
	start := time.Now()
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return nil, err
	}
	cfg, cfgPath, err := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
	if err != nil {
		return nil, err
	}

	// Read main .env early for DB credentials and register any secrets in the masker.
	mainEnv := loadFirstEnvMap(wt.MainRepoPath, cfg.Env.Files, r.Masker)
	var secretVals []string
	for k, v := range mainEnv {
		if redact.IsSensitiveKey(k) {
			secretVals = append(secretVals, v)
		}
	}

	client, err := daemon.EnsureRunning(r.HomeDir, cfg.Proxy.Port)
	if err != nil {
		return nil, err
	}
	proxyPort := client.Meta().ProxyPort

	// 1. Register worktree lease in daemon first so we obtain deterministic Redis DB slot and dedicated SMTP sink port.
	rec, err := client.RegisterWorktree(ctx, daemon.RegisterParams{
		WorktreePath: wt.WorktreePath,
		MainRepoPath: wt.MainRepoPath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Branch:       wt.Branch,
		DBMode:       cfg.Database.Mode,
		Secrets:      secretVals,
	})
	if err != nil {
		return nil, err
	}

	origin := fmt.Sprintf("http://%s.%s.localhost:%d", wt.Slug, cfg.Project, proxyPort)
	inboxURL := fmt.Sprintf("http://inbox.%s.%s.localhost:%d", wt.Slug, cfg.Project, proxyPort)
	webhookURL := inboxURL + "/webhook"

	serviceOrigins := make(map[string]string, len(cfg.Services))
	for name := range cfg.Services {
		serviceOrigins[name] = fmt.Sprintf("http://%s.%s.%s.localhost:%d", name, wt.Slug, cfg.Project, proxyPort)
	}

	// 2. Provision safe dependencies & isolate mutable framework caches.
	depRes, err := deps.Provision(r.HomeDir, wt.MainRepoPath, wt.WorktreePath, cfg, freshDeps)
	if err != nil {
		return nil, err
	}

	storagePath := ""
	if cfg.Guard.StorageIsolate {
		storagePath = filepath.Join(wt.WorktreePath, ".arboveil", "storage")
		_ = os.MkdirAll(storagePath, 0o755)
	}

	// 3. Resolve deterministic DB target first so .env is written BEFORE migrate_cmd executes.
	_, _, plannedDBEnv := db.ResolveTarget(db.Options{
		MainRepoRoot: wt.MainRepoPath,
		WorktreeRoot: wt.WorktreePath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Config:       cfg.Database,
		MainEnv:      mainEnv,
	})

	// 4. Losslessly rewrite configured .env files (skip main checkout so developer .env and live keys are never modified).
	rctx := envfile.RewriteContext{
		WorktreeSlug:   wt.Slug,
		Origin:         origin,
		ServiceOrigins: serviceOrigins,
		Ports:          cfg.Env.Ports,
		DBDatabase:     plannedDBEnv,
		MailHost:       "127.0.0.1",
		MailPort:       rec.SMTPPort,
		InboxURL:       inboxURL,
		WebhookURL:     webhookURL,
		RedisDB:        rec.RedisDB,
		StoragePath:    storagePath,
	}
	var envResults []*envfile.RewriteResult
	for _, rel := range cfg.Env.Files {
		if wt.IsMain {
			envResults = append(envResults, &envfile.RewriteResult{
				File:    rel,
				Source:  "skipped (main checkout preserved untouched)",
				Skipped: true,
			})
			continue
		}
		er, err := envfile.IsolateFile(wt.MainRepoPath, wt.WorktreePath, rel, cfg, rctx, r.Masker)
		if err != nil {
			return nil, aperr.Wrap(err, "ENV_ISOLATE_FAILED", fmt.Sprintf("failed to isolate %s: %v", rel, err), "check [env] settings in arboveil.toml")
		}
		envResults = append(envResults, er)
	}

	// 5. Provision golden-template database clone (SQLite Online Backup / Postgres TEMPLATE / MySQL isolated DB)
	// now that the worktree's isolated .env file is on disk for migrate_cmd.
	wtEnv := loadFirstEnvMap(wt.WorktreePath, cfg.Env.Files, r.Masker)
	dbRes, err := db.Provision(ctx, db.Options{
		MainRepoRoot: wt.MainRepoPath,
		WorktreeRoot: wt.WorktreePath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Config:       cfg.Database,
		MainEnv:      mainEnv,
		WorktreeEnv:  wtEnv,
	}, false)
	if err != nil {
		return nil, err
	}

	// 6. Update worktree record in state.db with final DB metadata.
	rec, err = client.RegisterWorktree(ctx, daemon.RegisterParams{
		WorktreePath: wt.WorktreePath,
		MainRepoPath: wt.MainRepoPath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Branch:       wt.Branch,
		DBMode:       dbRes.Mode,
		DBName:       dbRes.DBName,
		DBPath:       dbRes.DBPath,
		GoldenPath:   dbRes.GoldenPath,
	})
	if err != nil {
		return nil, err
	}

	// 7. Run post_hydrate hooks if declared.
	wtEnv["ORIGIN"] = origin
	wtEnv["ARBOVEIL_ORIGIN"] = origin
	wtEnv["ARBOVEIL_INBOX_URL"] = inboxURL
	wtEnv["ARBOVEIL_WEBHOOK_URL"] = webhookURL
	wtEnv["ARBOVEIL_WORKTREE"] = wt.Slug
	wtEnv["ARBOVEIL_VITE_CACHE_DIR"] = filepath.Join(wt.WorktreePath, ".arboveil", "cache", "vite")
	wtEnv["VITE_CACHE_DIR"] = filepath.Join(wt.WorktreePath, ".arboveil", "cache", "vite")
	if rec.SMTPPort > 0 {
		wtEnv["MAIL_HOST"] = "127.0.0.1"
		wtEnv["MAIL_PORT"] = strconv.Itoa(rec.SMTPPort)
	}
	if rec.RedisDB > 0 {
		wtEnv["REDIS_DB"] = strconv.Itoa(rec.RedisDB)
	}
	if dbRes.EnvValue != "" && cfg.Database.EnvKey != "" {
		wtEnv[cfg.Database.EnvKey] = dbRes.EnvValue
	}

	for _, hook := range cfg.Hooks.PostHydrate {
		if err := runHookCommand(wt.WorktreePath, hook, wtEnv); err != nil {
			return nil, aperr.Wrap(err, "POST_HYDRATE_HOOK_FAILED", fmt.Sprintf("post_hydrate hook failed (%s): %v", hook, err), hook)
		}
	}

	return &hydrateOutput{
		Worktree:     wt,
		Config:       cfg,
		ConfigPath:   cfgPath,
		Record:       rec,
		ProxyPort:    proxyPort,
		Origin:       origin,
		InboxURL:     inboxURL,
		WebhookURL:   webhookURL,
		SMTPPort:     rec.SMTPPort,
		RedisDB:      rec.RedisDB,
		StoragePath:  storagePath,
		Database:     dbRes,
		Deps:         depRes,
		EnvFiles:     envResults,
		DurationMS:   time.Since(start).Milliseconds(),
		MergedEnv:    wtEnv,
		DaemonClient: client,
	}, nil
}

func (r *Runner) cmdHydrate(ctx context.Context, args []string) error {
	freshDeps := false
	for _, a := range args {
		if a == "--fresh-deps" {
			freshDeps = true
		}
	}
	out, err := r.performHydrate(ctx, freshDeps)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":           true,
			"project":      out.Config.Project,
			"worktree":     out.Worktree,
			"origin":       out.Origin,
			"inbox_url":    out.InboxURL,
			"webhook_url":  out.WebhookURL,
			"smtp_port":    out.SMTPPort,
			"redis_db":     out.RedisDB,
			"storage_path": out.StoragePath,
			"database":     out.Database,
			"deps":         out.Deps,
			"env_files":    out.EnvFiles,
			"duration_ms":  out.DurationMS,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Hydrated %s (%dms)\n", out.Worktree.Slug, out.DurationMS)
	fmt.Fprintf(r.Stdout, "Origin: %s\nInbox:  %s (SMTP 127.0.0.1:%d)\n", out.Origin, out.InboxURL, out.SMTPPort)
	return nil
}

func (r *Runner) cmdUp(ctx context.Context, args []string) error {
	freshDeps := false
	timeoutSec := 30
	for i := 0; i < len(args); i++ {
		switch {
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

	out, err := r.performHydrate(ctx, freshDeps)
	if err != nil {
		return err
	}
	services, err := out.DaemonClient.Up(ctx, out.Worktree.WorktreePath, out.Config.Project, out.Worktree.Slug, *out.Config, out.MergedEnv, timeoutSec)
	if err != nil {
		return err
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":           true,
			"project":      out.Config.Project,
			"worktree":     out.Worktree,
			"origin":       out.Origin,
			"inbox_url":    out.InboxURL,
			"webhook_url":  out.WebhookURL,
			"smtp_port":    out.SMTPPort,
			"redis_db":     out.RedisDB,
			"storage_path": out.StoragePath,
			"database":     out.Database,
			"deps":         out.Deps,
			"services":     services,
			"hydrate_ms":   out.DurationMS,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Ready: %s\n", out.Origin)
	for _, s := range services {
		fmt.Fprintf(r.Stdout, "  - %-12s %s (pid %d, port %d)\n", s.Name, s.Origin, s.PID, s.Port)
	}
	fmt.Fprintf(r.Stdout, "Inbox: %s (SMTP 127.0.0.1:%d)\n", out.InboxURL, out.SMTPPort)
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

func (r *Runner) cmdExec(ctx context.Context, args []string) error {
	cmdArgs := args
	for i, a := range args {
		if a == "--" {
			cmdArgs = args[i+1:]
			break
		}
	}
	if len(cmdArgs) == 0 {
		return aperr.New("EXEC_MISSING_COMMAND", "no command provided to exec", "arboveil exec -- <command> [args...]")
	}
	out, err := r.performHydrate(ctx, false)
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Dir = out.Worktree.WorktreePath
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	for k, v := range out.MergedEnv {
		envMap[k] = v
	}
	for k, v := range envMap {
		cmd.Env = append(cmd.Env, k+"="+v)
	}

	if r.JSONOut {
		var stdoutBuf, stderrBuf strings.Builder
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
		runErr := cmd.Run()
		exitCode := 0
		if runErr != nil {
			if ee, ok := runErr.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			} else {
				return aperr.Wrap(runErr, "EXEC_FAILED", runErr.Error(), strings.Join(cmdArgs, " "))
			}
		}
		payload := map[string]any{
			"ok":        exitCode == 0,
			"exit_code": exitCode,
			"worktree":  out.Worktree.Slug,
			"origin":    out.Origin,
			"stdout":    r.Masker.Scrub(stdoutBuf.String()),
			"stderr":    r.Masker.Scrub(stderrBuf.String()),
		}
		if exitCode != 0 {
			payload["code"] = "EXEC_NONZERO_EXIT"
			payload["reason"] = fmt.Sprintf("command exited with code %d", exitCode)
			payload["fix_command"] = "inspect stderr in this JSON output"
		}
		r.emitJSON(payload)
		if exitCode != 0 {
			return silentExitError{code: exitCode}
		}
		return nil
	}

	cmd.Stdin = r.Stdin
	cmd.Stdout = r.Stdout
	cmd.Stderr = r.Stderr
	return cmd.Run()
}

func (r *Runner) cmdLogs(ctx context.Context, args []string) error {
	var service string
	tail := 100
	stderrOnly := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--stderr":
			stderrOnly = true
		case args[i] == "--tail" && i+1 < len(args):
			i++
			if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
				tail = n
			}
		case strings.HasPrefix(args[i], "--tail="):
			if n, err := strconv.Atoi(strings.TrimPrefix(args[i], "--tail=")); err == nil && n > 0 {
				tail = n
			}
		case !strings.HasPrefix(args[i], "-") && service == "":
			service = args[i]
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil up --json")
	}
	lines, err := client.Logs(ctx, wt.WorktreePath, service, tail, stderrOnly)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":       true,
			"worktree": wt.Slug,
			"service":  service,
			"lines":    lines,
		})
		return nil
	}
	for _, l := range lines {
		fmt.Fprintf(r.Stdout, "%s [%s:%s] %s\n", l.Timestamp.Format(time.RFC3339), l.Service, l.Stream, l.Line)
	}
	return nil
}

func (r *Runner) cmdTrace(ctx context.Context, args []string) error {
	errorsOnly := false
	limit := 50
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--errors":
			errorsOnly = true
		case args[i] == "--limit" && i+1 < len(args):
			i++
			if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
				limit = n
			}
		case strings.HasPrefix(args[i], "--limit="):
			if n, err := strconv.Atoi(strings.TrimPrefix(args[i], "--limit=")); err == nil && n > 0 {
				limit = n
			}
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil up --json")
	}
	entries, err := client.Trace(ctx, wt.WorktreePath, errorsOnly, limit)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":          true,
			"worktree":    wt.Slug,
			"errors_only": errorsOnly,
			"count":       len(entries),
			"traces":      entries,
		})
		return nil
	}
	for _, tr := range entries {
		fmt.Fprintf(r.Stdout, "%d %s %s (%dms, svc=%s)\n", tr.Status, tr.Method, tr.Path, tr.LatencyMS, tr.Service)
		if tr.ResponseSnippet != "" {
			fmt.Fprintf(r.Stdout, "  body: %s\n", tr.ResponseSnippet)
		}
		for _, sl := range tr.StderrLines {
			fmt.Fprintf(r.Stdout, "  stderr: %s\n", sl)
		}
	}
	return nil
}

func (r *Runner) cmdInbox(ctx context.Context, args []string) error {
	clear := false
	for _, a := range args {
		if a == "--clear" {
			clear = true
		}
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil hydrate --json")
	}
	if clear {
		if err := client.ClearInbox(ctx, wt.WorktreePath); err != nil {
			return err
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "worktree": wt.Slug, "cleared": true})
		} else {
			fmt.Fprintf(r.Stdout, "Cleared inbox for %s\n", wt.Slug)
		}
		return nil
	}
	smtpPort, msgs, err := client.Inbox(ctx, wt.WorktreePath)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":        true,
			"worktree":  wt.Slug,
			"smtp_port": smtpPort,
			"count":     len(msgs),
			"messages":  msgs,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Inbox for %s (SMTP 127.0.0.1:%d): %d captured messages\n", wt.Slug, smtpPort, len(msgs))
	for _, m := range msgs {
		if m.Kind == "email" {
			fmt.Fprintf(r.Stdout, "  [email] %s -> %s: %s\n", m.From, strings.Join(m.To, ","), m.Subject)
		} else {
			fmt.Fprintf(r.Stdout, "  [webhook] %s %s (%d bytes)\n", m.Method, m.Path, m.SizeBytes)
		}
	}
	return nil
}

func (r *Runner) cmdDB(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return aperr.New("DB_USAGE", "expected `arboveil db reset`", "arboveil db reset --json")
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	cfg, _, err := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)
	if err != nil {
		return err
	}
	if cfg.Database.Mode == "none" {
		return aperr.New("DB_NOT_CONFIGURED", "database isolation is disabled (mode = \"none\")", "configure [database] in arboveil.toml")
	}
	mainEnv := loadFirstEnvMap(wt.MainRepoPath, cfg.Env.Files, r.Masker)
	wtEnv := loadFirstEnvMap(wt.WorktreePath, cfg.Env.Files, r.Masker)
	res, err := db.Provision(ctx, db.Options{
		MainRepoRoot: wt.MainRepoPath,
		WorktreeRoot: wt.WorktreePath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Config:       cfg.Database,
		MainEnv:      mainEnv,
		WorktreeEnv:  wtEnv,
	}, true)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":       true,
			"worktree": wt.Slug,
			"database": res,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Reset database %s (%s) in %dms\n", res.DBName, res.Mode, res.DurationMS)
	return nil
}

func (r *Runner) cmdLS(ctx context.Context, args []string) error {
	showAll := false
	for _, a := range args {
		if a == "--all" {
			showAll = true
		}
	}

	// Trigger GC reconciliation if daemon is running so ls never shows dead orphaned worktrees.
	var reaped []daemon.ReapedWorktree
	client, _, daemonErr := daemon.Connect(r.HomeDir)
	if daemonErr == nil {
		reaped, _ = client.GC(ctx)
	}

	store, err := state.Open(r.HomeDir)
	if err != nil {
		return err
	}
	defer store.Close()

	projectFilter := ""
	if !showAll {
		if wt, werr := gitwt.Detect(r.Cwd); werr == nil {
			if cfg, _, cerr := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath); cerr == nil {
				projectFilter = cfg.Project
			}
		}
	}

	records, err := store.ListWorktrees(projectFilter)
	if err != nil {
		return err
	}

	type lsItem struct {
		state.WorktreeRecord
		Dirty    bool                       `json:"dirty"`
		Merged   bool                       `json:"merged"`
		Services []supervisor.ServiceStatus `json:"services"`
	}
	items := make([]lsItem, 0, len(records))
	for _, rec := range records {
		dirty := false
		merged := false
		if info, derr := gitwt.Detect(rec.WorktreePath); derr == nil {
			dirty = gitwt.IsDirty(rec.WorktreePath)
			merged = gitwt.IsBranchMerged(rec.MainRepoPath, info.Branch)
		}
		var svcs []supervisor.ServiceStatus
		if client != nil {
			svcs, _ = client.Services(ctx, rec.WorktreePath)
		}
		if svcs == nil {
			svcs = []supervisor.ServiceStatus{}
		}
		items = append(items, lsItem{
			WorktreeRecord: rec,
			Dirty:          dirty,
			Merged:         merged,
			Services:       svcs,
		})
	}

	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":        true,
			"count":     len(items),
			"worktrees": items,
			"reaped":    reaped,
		})
		return nil
	}
	if len(items) == 0 {
		fmt.Fprintln(r.Stdout, "No active worktrees.")
		return nil
	}
	for _, it := range items {
		fmt.Fprintf(r.Stdout, "%-24s %-16s %s  db=%s  dirty=%v\n", it.Slug, it.Branch, it.Origin, it.DBName, it.Dirty)
	}
	return nil
}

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

	// Check state.db WAL mode
	if store, err := state.Open(r.HomeDir); err != nil {
		hasFail = true
		checks = append(checks, checkItem{Name: "state_db", Status: "fail", Message: err.Error()})
	} else {
		jm, _ := store.JournalMode()
		_ = store.Close()
		checks = append(checks, checkItem{Name: "state_db", Status: "ok", Message: fmt.Sprintf("SQLite journal_mode=%s", jm)})
	}

	// Check daemon / proxy port
	proxyPort := config.DefaultProxyPort
	if cfg != nil {
		proxyPort = cfg.Proxy.Port
	}
	if _, health, err := daemon.Connect(r.HomeDir); err == nil {
		checks = append(checks, checkItem{Name: "daemon_proxy", Status: "ok", Message: fmt.Sprintf("daemon pid %d serving *.localhost on :%d", health.PID, health.ProxyPort)})
	} else {
		ln, lerr := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", proxyPort))
		if lerr != nil {
			hasFail = true
			checks = append(checks, checkItem{Name: "daemon_proxy", Status: "fail", Message: fmt.Sprintf("proxy port :%d is occupied by another process", proxyPort), Fix: "change [proxy] port in arboveil.toml"})
		} else {
			_ = ln.Close()
			checks = append(checks, checkItem{Name: "daemon_proxy", Status: "ok", Message: fmt.Sprintf("proxy port :%d is free for on-demand daemon", proxyPort)})
		}
	}

	// Check filesystem & junction capability
	fsName := deps.DetectFilesystem(r.Cwd)
	checks = append(checks, checkItem{Name: "filesystem_deps", Status: "ok", Message: fmt.Sprintf("volume filesystem=%s (safe dependency engine ready)", fsName)})

	// Check live-key warnings (all values strictly masked!)
	var liveWarnings []redact.LiveKeyFinding
	if wt != nil {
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
			// Harness integration check
			if len(rep.DetectedHarnesses) > 0 {
				checks = append(checks, checkItem{Name: "harnesses", Status: "ok", Message: "detected: " + strings.Join(rep.DetectedHarnesses, ", ")})
			} else {
				checks = append(checks, checkItem{Name: "harnesses", Status: "warn", Message: "no agent skill or AGENTS.md integration found", Fix: "arboveil integrate --json"})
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
			return nil
		}
		return nil
	}
	for _, c := range checks {
		fmt.Fprintf(r.Stdout, "[%-4s] %-16s %s\n", strings.ToUpper(c.Status), c.Name, c.Message)
	}
	return nil
}

func (r *Runner) cmdClean(ctx context.Context, args []string) error {
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	cfg, _, cfgErr := config.Load(wt.WorktreePath, wt.MainRepoPath, r.CfgPath)

	// Run pre_clean hooks if config exists.
	if cfgErr == nil {
		wtEnv := loadFirstEnvMap(wt.WorktreePath, cfg.Env.Files, r.Masker)
		for _, hook := range cfg.Hooks.PreClean {
			_ = runHookCommand(wt.WorktreePath, hook, wtEnv)
		}
	}

	// Read state record before daemon removes it so we know the exact DB name/path to drop.
	var dbName, dbPath string
	if store, serr := state.Open(r.HomeDir); serr == nil {
		if rec, gerr := store.GetWorktree(wt.WorktreePath); gerr == nil && rec != nil {
			dbName = rec.DBName
			dbPath = rec.DBPath
		}
		_ = store.Close()
	}

	if client, _, derr := daemon.Connect(r.HomeDir); derr == nil {
		_ = client.Clean(ctx, wt.WorktreePath)
	} else if store, serr := state.Open(r.HomeDir); serr == nil {
		_ = store.DeleteWorktree(wt.WorktreePath)
		_ = store.Close()
	}

	var unlinked []string
	if cfgErr == nil {
		mainEnv := loadFirstEnvMap(wt.MainRepoPath, cfg.Env.Files, r.Masker)
		_ = db.Drop(ctx, db.Options{
			MainRepoRoot: wt.MainRepoPath,
			WorktreeRoot: wt.WorktreePath,
			Project:      cfg.Project,
			Slug:         wt.Slug,
			Config:       cfg.Database,
			MainEnv:      mainEnv,
		}, dbName, dbPath)

		var uerr error
		unlinked, uerr = deps.CleanWorktree(wt.WorktreePath, wt.MainRepoPath, cfg)
		if uerr != nil {
			return aperr.Wrap(uerr, "CLEAN_DEPS_FAILED", fmt.Sprintf("failed to unlink dependencies safely: %v", uerr), "arboveil doctor --json")
		}
	}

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

func (r *Runner) cmdDaemon(ctx context.Context, args []string) error {
	sub := ""
	foreground := false
	proxyPort := config.DefaultProxyPort
	idleTimeout := 10 * time.Minute

	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "status" || args[i] == "stop" || args[i] == "start":
			sub = args[i]
		case args[i] == "--foreground":
			foreground = true
		case args[i] == "--proxy-port" && i+1 < len(args):
			i++
			if p, err := strconv.Atoi(args[i]); err == nil && p > 0 {
				proxyPort = p
			}
		case strings.HasPrefix(args[i], "--proxy-port="):
			if p, err := strconv.Atoi(strings.TrimPrefix(args[i], "--proxy-port=")); err == nil && p > 0 {
				proxyPort = p
			}
		case args[i] == "--idle-timeout" && i+1 < len(args):
			i++
			if d, err := time.ParseDuration(args[i]); err == nil {
				idleTimeout = d
			}
		}
	}

	switch sub {
	case "status":
		_, health, err := daemon.Connect(r.HomeDir)
		if err != nil {
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "running": false})
			} else {
				fmt.Fprintln(r.Stdout, "Daemon is not running.")
			}
			return nil
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "running": true, "health": health})
		} else {
			fmt.Fprintf(r.Stdout, "Daemon running (pid %d, proxy :%d, active worktrees %d)\n", health.PID, health.ProxyPort, health.RunningWorktrees)
		}
		return nil
	case "stop":
		c, _, err := daemon.Connect(r.HomeDir)
		if err != nil {
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "stopped": true, "note": "not running"})
			} else {
				fmt.Fprintln(r.Stdout, "Daemon is not running.")
			}
			return nil
		}
		_ = c.Shutdown(ctx)
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "stopped": true})
		} else {
			fmt.Fprintln(r.Stdout, "Daemon stopped.")
		}
		return nil
	default:
		if !foreground {
			c, err := daemon.EnsureRunning(r.HomeDir, proxyPort)
			if err != nil {
				return err
			}
			if r.JSONOut {
				r.emitJSON(map[string]any{"ok": true, "running": true, "pid": c.Meta().PID, "proxy_port": c.Meta().ProxyPort})
			} else {
				fmt.Fprintf(r.Stdout, "Daemon running (pid %d, proxy :%d)\n", c.Meta().PID, c.Meta().ProxyPort)
			}
			return nil
		}
		d, err := daemon.Start(daemon.Options{
			HomeDir:     r.HomeDir,
			ProxyPort:   proxyPort,
			IdleTimeout: idleTimeout,
		})
		if err != nil {
			return err
		}
		r.logf("arboveil daemon started (pid=%d proxy=:%d control=%s)", d.Meta().PID, d.Meta().ProxyPort, d.Meta().ControlAddr)
		d.RunUntilSignal()
		return nil
	}
}

func loadFirstEnvMap(root string, files []string, masker *redact.Masker) map[string]string {
	merged := make(map[string]string)
	for _, rel := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		doc := envfile.Parse(string(b))
		for k, v := range doc.Map() {
			if masker != nil {
				masker.AddEnv(k, v)
			}
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
	}
	return merged
}

func runHookCommand(dir, cmdStr string, env map[string]string) error {
	cmd := shell.Command(cmdStr)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		cmd.Env = append(cmd.Env, kv)
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
