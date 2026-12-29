package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
	"github.com/niks0501/arboveil/internal/redact"
)

// Version is stamped at release time with -ldflags "-X github.com/niks0501/arboveil/internal/cli.Version=<semver>".
// Unstamped builds (for example from a git checkout) keep the dev marker.
var Version = "dev"

// pseudoVersion matches the versions Go records for untagged commits, such as
// v0.0.0-20261218154843-55e2ad6bf724, which must not pass as a release.
var pseudoVersion = regexp.MustCompile(`\d{14}-[0-9a-f]{12}`)

// versionString prefers the stamped Version, then the tagged module version recorded by
// `go install module@vX.Y.Z`, and otherwise reports the dev marker.
func versionString() string {
	if Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v, tagged := taggedModuleVersion(info.Main.Version); tagged {
			return v
		}
	}
	return Version
}

// taggedModuleVersion reports whether a recorded module version names a release tag.
// Go records "(devel)" or a pseudo-version with a +dirty suffix for checkout builds.
func taggedModuleVersion(v string) (string, bool) {
	if v == "" || v == "(devel)" || pseudoVersion.MatchString(v) || strings.Contains(v, "+dirty") {
		return "", false
	}
	return strings.TrimPrefix(v, "v"), true
}

// Runner executes arboveil CLI commands with strict stdout JSON / stderr log separation.
type Runner struct {
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	IsTTY       bool
	Masker      *redact.Masker
	JSONOut     bool
	Compact     bool
	Cwd         string
	HomeDir     string
	CfgPath     string
	cwdExplicit bool
	linkedOnly  bool
	expectEnv   string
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
			r.emitJSON(map[string]any{"ok": true, "version": versionString(), "goos": runtime.GOOS, "goarch": runtime.GOARCH})
		} else {
			fmt.Fprintf(r.Stdout, "arboveil %s (%s/%s)\n", versionString(), runtime.GOOS, runtime.GOARCH)
		}
		return 0
	}

	if sub == "skill" {
		if err := r.cmdSkill(rest); err != nil {
			return r.emitError(err)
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

	// Before the bypass, which would otherwise answer for a refused checkout.
	if err := r.checkGuards(); err != nil {
		return r.emitError(err)
	}

	ctx := context.Background()
	// Preflight kill switch and local bypass.
	// Skip only setup commands (hydrate, up, init, integrate).
	// Fail loudly on exec and wt new so unisolated commands never run silently or report false success.
	// Stop and read-only commands (down, daemon, gc, ls, status, logs, trace, inbox, db, inspect, clean, doctor, wt rm) run normally.
	// hook handles bypass and auto-breaker itself to emit harness-native output.
	isBypassed := func() (bool, string) {
		var repoRoot string
		if wt, gerr := gitwt.Detect(r.Cwd); gerr == nil {
			repoRoot = wt.MainRepoPath
		}
		eff := health.CheckBypass(r.HomeDir, repoRoot)
		return eff.Bypassed, eff.Reason
	}
	switch sub {
	case "hydrate", "up", "init", "integrate":
		if bypassed, reason := isBypassed(); bypassed {
			if r.JSONOut {
				r.emitJSON(map[string]any{
					"ok":       true,
					"bypassed": true,
					"mode":     "harness_default",
					"reason":   reason,
				})
			} else {
				fmt.Fprintf(r.Stderr, "arboveil: bypassed (%s); skipping %s and using harness default workflow\n", reason, sub)
			}
			return 0
		}
	case "exec":
		if bypassed, reason := isBypassed(); bypassed {
			return r.emitError(aperr.New("BYPASSED", fmt.Sprintf("arboveil is bypassed (%s); refusing to run exec unisolated", reason), "arboveil bypass off --json"))
		}
	case "wt":
		if len(rest) > 0 {
			switch strings.ToLower(rest[0]) {
			case "new", "add":
				if bypassed, reason := isBypassed(); bypassed {
					return r.emitError(aperr.New("BYPASSED", fmt.Sprintf("arboveil is bypassed (%s); refusing to create an unisolated worktree", reason), "arboveil bypass off --json"))
				}
			}
		}
	}
	var cmdErr error
	switch sub {
	case "bypass":
		cmdErr = r.cmdBypass(rest)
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
	case "gc":
		cmdErr = r.cmdGC(ctx, rest)
	case "status":
		cmdErr = r.cmdStatus(ctx)
	case "ls":
		cmdErr = r.cmdLS(ctx, rest)
	case "doctor":
		cmdErr = r.cmdDoctor(ctx, rest)
	case "clean":
		cmdErr = r.cmdClean(ctx, rest)
	case "hook":
		cmdErr = r.cmdHook(ctx, rest)
	case "wt":
		cmdErr = r.cmdWT(ctx, rest)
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

// extractGlobalFlags pulls --json, --compact, --cwd, --home, --config whether placed before or after the
// subcommand, stopping before `--` so `arboveil exec -- <cmd>` never swallows child flags.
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
		case a == "--linked-only":
			r.linkedOnly = true
		case a == "--expect-env" || strings.HasPrefix(a, "--expect-env="):
			name, inline := strings.CutPrefix(a, "--expect-env=")
			if !inline {
				name = ""
				if i+1 < len(args) {
					i++
					name = args[i]
				}
			}
			if name == "" || strings.HasPrefix(name, "-") {
				return "", nil, aperr.New("INVALID_FLAG", "--expect-env requires a variable name", "arboveil --expect-env <VAR> ...")
			}
			r.expectEnv = name
		// `exec sh -c ...` needs no `--`, so a -c or --compact after exec's command is the command's own.
		case (a == "--compact" || a == "-c") && !(sub == "exec" && execCommandStarted(rest)):
			r.JSONOut, r.Compact = true, true
		case a == "--cwd":
			if i+1 >= len(args) {
				return "", nil, aperr.New("INVALID_FLAG", "--cwd requires a path argument", "arboveil --cwd <path> ...")
			}
			i++
			r.Cwd = args[i]
			r.cwdExplicit = true
		case strings.HasPrefix(a, "--cwd="):
			r.Cwd = strings.TrimPrefix(a, "--cwd=")
			r.cwdExplicit = true
		case a == "--home":
			if i+1 >= len(args) || args[i+1] == "" {
				return "", nil, aperr.New("INVALID_FLAG", "--home requires a path argument", "arboveil --home <path> ...")
			}
			i++
			r.HomeDir = args[i]
		case a == "--home=":
			return "", nil, aperr.New("INVALID_FLAG", "--home requires a path argument", "arboveil --home <path> ...")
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

// checkGuards refuses a checkout the caller did not mean to act on, for a
// launcher that cannot verify its own directory.
func (r *Runner) checkGuards() error {
	if !r.linkedOnly && r.expectEnv == "" {
		return nil
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	if r.linkedOnly && wt.IsMain {
		return aperr.New("NOT_LINKED_WORKTREE", "--linked-only refuses the main checkout", "run from a linked worktree, or create one with arboveil wt new <branch>")
	}
	if r.expectEnv == "" {
		return nil
	}
	value := os.Getenv(r.expectEnv)
	if filepath.IsAbs(value) {
		want, wantErr := os.Stat(value)
		got, gotErr := os.Stat(wt.WorktreePath)
		if wantErr == nil && gotErr == nil && os.SameFile(want, got) {
			return nil
		}
	}
	return aperr.New("EXPECT_ENV_MISMATCH",
		fmt.Sprintf("%s does not name the current worktree %s", r.expectEnv, wt.WorktreePath),
		"set "+r.expectEnv+" to the worktree root and pass it as --cwd")
}

func (r *Runner) emitJSON(v any) {
	marshal := r.Masker.MarshalIndentedJSON
	if r.Compact {
		marshal = r.Masker.MarshalCompactJSON
	}
	b, err := marshal(v)
	if err != nil {
		const code aperr.Code = "JSON_ENCODE_ERROR"
		fmt.Fprintf(r.Stdout, "{\"ok\":false,\"code\":%q,\"reason\":%q}\n", code, r.Masker.Scrub(err.Error()))
		return
	}
	fmt.Fprintln(r.Stdout, string(b))
}

func (r *Runner) emitError(err error) int {
	ae := aperr.From(err)
	cleanReason := r.Masker.Scrub(ae.Reason)
	cleanFix := r.Masker.Scrub(ae.FixCommand)
	cls := aperr.Classify(ae.Code)
	if r.JSONOut {
		details := map[string]any{}
		for k, v := range ae.Details {
			details[k] = v
		}
		if _, ok := details["category"]; !ok {
			details["category"] = cls.Category
		}
		if _, ok := details["fallback_safe"]; !ok {
			details["fallback_safe"] = cls.FallbackSafe
		}
		if _, ok := details["recommended_mode"]; !ok {
			details["recommended_mode"] = cls.RecommendedMode
		}
		if _, ok := details["fallback_hint"]; !ok {
			details["fallback_hint"] = r.Masker.Scrub(cls.FallbackHint)
		}
		payload := map[string]any{
			"ok":          false,
			"code":        ae.Code,
			"reason":      cleanReason,
			"fix_command": cleanFix,
			"details":     details,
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
  skill install --global Enable the bundled user skill (preview with --dry-run; see skill --help)
  integrate              Main checkout: --harnesses universal,codex,gemini,cursor,opencode,antigravity,claude-skill
                         Existing execution targets: claude,pi,git or all
  integrate --startup codex,gemini,antigravity,claude
                         Approve reviewed config for the current checkout's startup hydration.
                         Codex writes .codex/hooks.json in the main checkout; other hosts write
                         the current checkout. Repeat after config changes. Inspect with inspect or doctor.
  integrate --remove-startup <same list>  Remove current checkout's startup approval and managed handlers
                         (keeping main .codex/hooks.json while another registered checkout stays approved).
                         Host loading unknown: Codex /hooks review, Gemini trusted folder,
                         Antigravity single trusted workspace, Claude trusted project (-p may bypass).
                         Claude WorktreeRemove only covers custom-created worktrees;
                         use explicit clean for Git worktrees. No checkout deletion by hooks.
  hydrate                Isolate .env, safe dependencies, DB clone, and mail/webhook sink
  up [--restart]         Start services or reuse the running stack
  status                 Read this worktree’s lease and services in one call
  gc --deps [--keep N]   Remove unused dependency pools, keeping N most recent
  gc --db [--keep-templates N] [--dry-run]
                         Remove unused database templates and abandoned staging databases
  down                   Stop supervised services for this worktree
  exec -- <cmd>          Run a command with this worktree's isolated environment
  logs [service]         Show scoped stdout/stderr logs, kept after a stop until the next healthy start
                         --tail N, --stderr, --summary (counts and last error per service)
  trace [--errors]       Show Proxy Flight Recorder requests and correlated 5xx stderr
                         --limit N, --status 404,5xx
  inbox [--clear]        Show captured local SMTP emails and HTTP webhooks
                         logs, trace and inbox filter with --since 5m|<time> and --grep <regexp>;
                         logs and trace take --service, trace and inbox take --path.
                         --wait 30s returns at the first match, or after at most 60s
  db reset               Restore this worktree's database from the golden template
  ls [--all] [--refresh] List active worktrees, origins, services, DBs, and git status
                         --summary (short rows), --overlaps (files other worktrees also changed)
  doctor [--parallel]    Validate config, proxy, NTFS/CoW safety, live keys, and hooks
                         --parallel adds advisory service port, working directory and
                         migration checks
  bypass on|off|status   Manage local gitignored bypass (--project|--global, --reason)
  clean                  Stop services, drop ephemeral DB, safely unlink junctions & lease
  clean --merged [--dry-run]
                         Release every hydrated linked worktree already merged (checkouts stay)
  wt new|rm <branch>     Create+hydrate or safely remove a git worktree (--force overrides guards)
  hook <event>           Quiet harness hook runner (session-start | worktree-remove | post-checkout)
  daemon                 Manage the on-demand local daemon (status | stop | --foreground)

Global flags:
  --json                 Emit pure schema-valid JSON on stdout; logs go to stderr
  --compact, -c          The same JSON on one line (implies --json)
  --cwd <path>           Run as if invoked in <path>
  --home <path>          Override state directory (default: ~/.arboveil or $ARBOVEIL_HOME)
                         For skill, override the user home unless --user-home is given
  --config <path>        Explicit path to arboveil.toml
  --linked-only          Refuse to run in the main checkout
  --expect-env <VAR>     Refuse unless $VAR is the absolute path of the current worktree
`
	fmt.Fprint(r.Stdout, usage)
}

// --- Commands ---
