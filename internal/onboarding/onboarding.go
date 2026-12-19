package onboarding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
)

// EnvKeyFact describes one discovered .env key with sensitive values always masked.
type EnvKeyFact struct {
	Key        string `json:"key"`
	Sensitive  bool   `json:"sensitive"`
	LiveKey    bool   `json:"live_key,omitempty"`
	MaskedHint string `json:"masked_hint,omitempty"`
	Suggested  string `json:"suggested_action"` // share | rewrite | suffix | port | guard
}

// EnvFileFact summarizes one .env or .env.example file in the repository.
type EnvFileFact struct {
	Path      string       `json:"path"`
	IsExample bool         `json:"is_example"`
	Keys      []EnvKeyFact `json:"keys"`
}

// Question is one Prompt-to-Setup ambiguity returned by `arboveil inspect --json`.
type Question struct {
	ID          string   `json:"id"`
	Prompt      string   `json:"prompt"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
}

// InspectReport is the structured JSON output of `arboveil inspect --json`.
type InspectReport struct {
	Project           string                          `json:"project"`
	RepoRoot          string                          `json:"repo_root"`
	HasConfig         bool                            `json:"has_config"`
	Stacks            []string                        `json:"stacks"`
	PackageManagers   []string                        `json:"package_managers"`
	Lockfiles         []string                        `json:"lockfiles"`
	DepPaths          []string                        `json:"dep_paths"`
	EnvFiles          []EnvFileFact                   `json:"env_files"`
	LiveKeyWarnings   []redact.LiveKeyFinding         `json:"live_key_warnings"`
	SkillStates       map[string]string               `json:"skill_states"`
	DetectedHarnesses []string                        `json:"detected_harnesses"`
	SuggestedDatabase string                          `json:"suggested_database"`
	SuggestedServices map[string]config.ServiceConfig `json:"suggested_services"`
	Questions         []Question                      `json:"questions"`
}

// InitSpec is the deterministic JSON payload accepted by `arboveil init --from-json`.
type InitSpec struct {
	Project       string                          `json:"project,omitempty"`
	ProxyPort     int                             `json:"proxy_port,omitempty"`
	EnvFiles      []string                        `json:"env_files,omitempty"`
	DefaultPolicy string                          `json:"default_policy,omitempty"`
	Share         []string                        `json:"share,omitempty"`
	Rewrite       map[string]string               `json:"rewrite,omitempty"`
	Suffix        []string                        `json:"suffix,omitempty"`
	Services      map[string]config.ServiceConfig `json:"services,omitempty"`
	DepsStrategy  string                          `json:"deps_strategy,omitempty"`
	DepPaths      []string                        `json:"dep_paths,omitempty"`
	Lockfiles     []string                        `json:"lockfiles,omitempty"`
	DatabaseMode  string                          `json:"database_mode,omitempty"`
	DatabaseKey   string                          `json:"database_env_key,omitempty"`
	GoldenPath    string                          `json:"golden_path,omitempty"`
	MigrateCmd    string                          `json:"migrate_cmd,omitempty"`
	Guard         *config.GuardConfig             `json:"guard,omitempty"`
}

var skipWalkDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	".arboveil":    true,
	"dist":         true,
	"build":        true,
	".next":        true,
	".nuxt":        true,
	"target":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
	"storage":      true,
	"tmp":          true,
	".turbo":       true,
	".cache":       true,
	"coverage":     true,
}

var lockfileManagers = map[string]string{
	"pnpm-lock.yaml":    "pnpm",
	"bun.lock":          "bun",
	"bun.lockb":         "bun",
	"package-lock.json": "npm",
	"yarn.lock":         "yarn",
	"composer.lock":     "composer",
	"uv.lock":           "uv",
}

// Inspect scans repoRoot (including nested monorepo packages) for stacks, .env keys (masked), live-key hazards, and harness setup.
func Inspect(repoRoot string, masker *redact.Masker) (*InspectReport, error) {
	if masker == nil {
		masker = redact.NewMasker()
	}
	report := &InspectReport{
		Project:           gitwt.Slug(filepath.Base(repoRoot)),
		RepoRoot:          repoRoot,
		HasConfig:         fileExists(filepath.Join(repoRoot, config.ConfigFileName)),
		Stacks:            []string{},
		PackageManagers:   []string{},
		Lockfiles:         []string{},
		DepPaths:          []string{},
		EnvFiles:          []EnvFileFact{},
		LiveKeyWarnings:   []redact.LiveKeyFinding{},
		DetectedHarnesses: []string{},
		SuggestedDatabase: "none",
		SuggestedServices: map[string]config.ServiceConfig{},
		Questions:         []Question{},
	}

	stackSet := map[string]bool{}
	pmSet := map[string]bool{}
	depSet := map[string]bool{}
	lockSet := map[string]bool{}
	var envCandidates []string
	var sqliteFiles []string

	const maxWalkDepth = 4
	_ = filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)

		depth := 0
		if rel != "." {
			depth = strings.Count(rel, "/") + 1
		}

		if d.IsDir() {
			name := d.Name()
			if rel != "." {
				if skipWalkDirs[name] || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				if depth > maxWalkDepth {
					return filepath.SkipDir
				}
			}
			return nil
		}

		name := d.Name()
		relDir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))

		switch name {
		case ".env", ".env.example":
			envCandidates = append(envCandidates, rel)
		case "artisan":
			stackSet["php"] = true
			stackSet["laravel"] = true
			depSet[relJoin(relDir, "vendor")] = true
			svcName := scopedServiceName("api", relDir)
			if _, exists := report.SuggestedServices[svcName]; !exists {
				svc := config.ServiceConfig{
					Cmd:   "php artisan serve --host=127.0.0.1 --port=${PORT}",
					Ready: "http://127.0.0.1:${PORT}/up",
					Route: "/",
				}
				if relDir != "." {
					svc.Cwd = relDir
				}
				report.SuggestedServices[svcName] = svc
			}
		case "composer.json":
			stackSet["php"] = true
			depSet[relJoin(relDir, "vendor")] = true
		case "package.json":
			stackSet["node"] = true
			depSet[relJoin(relDir, "node_modules")] = true
			if pkgBytes, rerr := os.ReadFile(path); rerr == nil {
				inspectPackageJSON(report, stackSet, relDir, string(pkgBytes))
			}
		default:
			if pm, ok := lockfileManagers[name]; ok {
				lockSet[rel] = true
				pmSet[pm] = true
				if pm == "uv" {
					stackSet["python"] = true
				}
			} else if strings.HasSuffix(name, ".sqlite") || strings.HasSuffix(name, ".db") {
				sqliteFiles = append(sqliteFiles, rel)
			}
		}
		return nil
	})

	sortEnvCandidates(envCandidates)

	dbEngines := map[string]bool{}
	hasExplicitDBName := false
	hasNonExampleEnv := false
	hasAnyEnvKey := false
	hasSensitiveOrLiveKey := false

	for _, rel := range envCandidates {
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		isExample := strings.HasSuffix(rel, ".example")
		if !isExample {
			hasNonExampleEnv = true
		}
		doc := envfile.Parse(string(b))
		ef := EnvFileFact{
			Path:      rel,
			IsExample: isExample,
		}
		for _, k := range doc.Keys() {
			hasAnyEnvKey = true
			v, _ := doc.Get(k)
			masker.AddEnv(k, v)
			sens := redact.IsSensitiveKey(k)
			pattern, isLive := redact.DetectLiveKey(v)
			if sens || isLive {
				hasSensitiveOrLiveKey = true
			}
			if isLive {
				report.LiveKeyWarnings = append(report.LiveKeyWarnings, redact.LiveKeyFinding{
					File:    rel,
					Key:     k,
					Pattern: pattern,
					Masked:  redact.MaskValue(v),
				})
			}

			upperK := strings.ToUpper(k)
			lowerV := strings.ToLower(strings.TrimSpace(v))
			if upperK == "DB_CONNECTION" || upperK == "DATABASE_URL" {
				switch {
				case strings.Contains(lowerV, "sqlite"):
					dbEngines["sqlite-backup"] = true
					if upperK == "DATABASE_URL" && hasURLPath(lowerV) {
						hasExplicitDBName = true
					}
				case strings.Contains(lowerV, "pgsql") || strings.Contains(lowerV, "postgres"):
					dbEngines["pg-template"] = true
					if upperK == "DATABASE_URL" && hasURLPath(lowerV) {
						hasExplicitDBName = true
					}
				case strings.Contains(lowerV, "mysql") || strings.Contains(lowerV, "mariadb"):
					dbEngines["mysql"] = true
					if upperK == "DATABASE_URL" && hasURLPath(lowerV) {
						hasExplicitDBName = true
					}
				}
			}
			if upperK == "DB_DATABASE" && strings.TrimSpace(v) != "" {
				hasExplicitDBName = true
			}

			hint := ""
			if sens || isLive {
				hint = redact.MaskValue(v)
			}
			ef.Keys = append(ef.Keys, EnvKeyFact{
				Key:        k,
				Sensitive:  sens,
				LiveKey:    isLive,
				MaskedHint: hint,
				Suggested:  suggestKeyAction(k),
			})
		}
		report.EnvFiles = append(report.EnvFiles, ef)
	}

	if len(dbEngines) > 0 {
		for _, candidate := range []string{"mysql", "pg-template", "sqlite-backup"} {
			if dbEngines[candidate] {
				report.SuggestedDatabase = candidate
				break
			}
		}
	} else if len(sqliteFiles) > 0 {
		report.SuggestedDatabase = "sqlite-backup"
	}

	report.DetectedHarnesses, report.SkillStates = detectIntegrations(repoRoot)

	report.Stacks = sortedKeys(stackSet)
	report.PackageManagers = sortedKeys(pmSet)
	report.Lockfiles = sortedKeys(lockSet)
	report.DepPaths = sortedKeys(depSet)

	// Emit questions only for genuine ambiguities when arboveil.toml does not yet exist.
	if !report.HasConfig {
		dbAmbiguous := len(dbEngines) > 1 || (len(dbEngines) == 1 && !hasExplicitDBName && len(sqliteFiles) == 0)
		if dbAmbiguous {
			report.Questions = append(report.Questions, Question{
				ID:          "database_mode",
				Prompt:      "How should arboveil isolate databases across parallel worktrees?",
				Options:     []string{"sqlite-backup", "pg-template", "mysql", "none"},
				Recommended: report.SuggestedDatabase,
			})
		}

		if len(report.Lockfiles) > 0 || len(report.DepPaths) > 0 {
			report.Questions = append(report.Questions, Question{
				ID:          "deps_strategy",
				Prompt:      "Which dependency isolation strategy should arboveil use?",
				Options:     []string{"auto", "hash-pool", "store", "cow", "install", "none"},
				Recommended: "auto",
			})
		}

		if len(report.EnvFiles) > 0 && (hasSensitiveOrLiveKey || len(report.EnvFiles) > 1 || (hasNonExampleEnv && hasAnyEnvKey)) {
			report.Questions = append(report.Questions, Question{
				ID:          "env_policy",
				Prompt:      "How should unlisted .env keys be handled when hydrating a worktree?",
				Options:     []string{"copy-safe", "template-only", "strict"},
				Recommended: "copy-safe",
			})
		}
	}

	return report, nil
}

func inspectPackageJSON(report *InspectReport, stackSet map[string]bool, relDir, pkgStr string) {
	dirFull := report.RepoRoot
	if relDir != "." {
		dirFull = filepath.Join(report.RepoRoot, filepath.FromSlash(relDir))
	}
	setCwd := func(s config.ServiceConfig) config.ServiceConfig {
		if relDir != "." {
			s.Cwd = relDir
		}
		return s
	}

	if strings.Contains(pkgStr, `"vite"`) || fileExists(filepath.Join(dirFull, "vite.config.ts")) || fileExists(filepath.Join(dirFull, "vite.config.js")) {
		stackSet["vite"] = true
		name := scopedServiceName("vite", relDir)
		report.SuggestedServices[name] = setCwd(config.ServiceConfig{
			Cmd:   "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort",
			Ready: "tcp://127.0.0.1:${PORT}",
			HMR:   true,
		})
	}
	if strings.Contains(pkgStr, `"next"`) {
		stackSet["nextjs"] = true
		name := scopedServiceName("web", relDir)
		report.SuggestedServices[name] = setCwd(config.ServiceConfig{
			Cmd:   "npm run dev -- --hostname 127.0.0.1 --port ${PORT}",
			Ready: "http://127.0.0.1:${PORT}",
			Route: "/",
		})
	} else if relDir == "." {
		if _, hasAPI := report.SuggestedServices["api"]; !hasAPI {
			if _, hasWeb := report.SuggestedServices["web"]; !hasWeb {
				report.SuggestedServices["app"] = config.ServiceConfig{
					Cmd:   "npm start",
					Ready: "http://127.0.0.1:${PORT}/health",
					Route: "/",
				}
			}
		}
	}
}

func scopedServiceName(base, relDir string) string {
	if relDir == "." || relDir == "" {
		return base
	}
	return gitwt.Slug(relDir) + "-" + base
}

func relJoin(relDir, elem string) string {
	if relDir == "." || relDir == "" {
		return elem
	}
	return relDir + "/" + elem
}

func sortEnvCandidates(paths []string) {
	sort.Slice(paths, func(i, j int) bool {
		di := strings.Count(paths[i], "/")
		dj := strings.Count(paths[j], "/")
		if di != dj {
			return di < dj
		}
		dirI := filepath.Dir(paths[i])
		dirJ := filepath.Dir(paths[j])
		if dirI == dirJ && paths[i] != paths[j] {
			return !strings.HasSuffix(paths[i], ".example")
		}
		return paths[i] < paths[j]
	})
}

func hasURLPath(lowerURL string) bool {
	idx := strings.Index(lowerURL, "://")
	if idx < 0 {
		return false
	}
	rest := strings.TrimPrefix(lowerURL[idx+3:], "/")
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		return len(strings.TrimSpace(rest[slash+1:])) > 0
	}
	return false
}

// Init writes arboveil.toml and updates .gitignore deterministically from spec (merging with inspected defaults).
func Init(repoRoot string, spec *InitSpec, masker *redact.Masker) (*config.Config, string, bool, error) {
	inspected, err := Inspect(repoRoot, masker)
	if err != nil {
		return nil, "", false, err
	}
	if spec == nil {
		spec = &InitSpec{}
	}

	cfg := &config.Config{
		Version: config.SchemaVersion,
		Project: inspected.Project,
		Proxy:   config.ProxyConfig{Port: config.DefaultProxyPort},
		Env: config.EnvConfig{
			Files:         collectPrimaryEnvFiles(inspected.EnvFiles),
			DefaultPolicy: "copy-safe",
			Rewrite:       map[string]string{"APP_URL": "${ORIGIN}"},
			Suffix:        []string{"CACHE_PREFIX", "SESSION_COOKIE"},
		},
		Services: inspected.SuggestedServices,
		Deps: config.DepsConfig{
			Strategy:  "auto",
			Paths:     inspected.DepPaths,
			Lockfiles: inspected.Lockfiles,
		},
		Database: config.DatabaseConfig{
			Mode:   inspected.SuggestedDatabase,
			EnvKey: "DB_DATABASE",
		},
		Guard: config.GuardConfig{
			MailSink:       true,
			WebhookSink:    true,
			RedisIsolate:   true,
			StorageIsolate: true,
			BlockLiveKeys:  true,
		},
	}

	if spec.Project != "" {
		cfg.Project = spec.Project
	}
	if spec.ProxyPort > 0 {
		cfg.Proxy.Port = spec.ProxyPort
	}
	if len(spec.EnvFiles) > 0 {
		cfg.Env.Files = spec.EnvFiles
	}
	if spec.DefaultPolicy != "" {
		cfg.Env.DefaultPolicy = spec.DefaultPolicy
	}
	if len(spec.Share) > 0 {
		cfg.Env.Share = spec.Share
	}
	if len(spec.Rewrite) > 0 {
		cfg.Env.Rewrite = spec.Rewrite
	}
	if len(spec.Suffix) > 0 {
		cfg.Env.Suffix = spec.Suffix
	}
	if len(spec.Services) > 0 {
		cfg.Services = spec.Services
	}
	if spec.DepsStrategy != "" {
		cfg.Deps.Strategy = spec.DepsStrategy
	}
	if len(spec.DepPaths) > 0 {
		cfg.Deps.Paths = spec.DepPaths
	}
	if len(spec.Lockfiles) > 0 {
		cfg.Deps.Lockfiles = spec.Lockfiles
	}
	if spec.DatabaseMode != "" {
		cfg.Database.Mode = spec.DatabaseMode
	}
	if spec.DatabaseKey != "" {
		cfg.Database.EnvKey = spec.DatabaseKey
	}
	if spec.GoldenPath != "" {
		cfg.Database.GoldenPath = spec.GoldenPath
	}
	if spec.MigrateCmd != "" {
		cfg.Database.MigrateCmd = spec.MigrateCmd
	}
	if spec.Guard != nil {
		cfg.Guard = *spec.Guard
	}

	cfg.ApplyDefaults(filepath.Base(repoRoot))
	if err := cfg.Validate(); err != nil {
		return nil, "", false, err
	}

	tomlBytes, err := cfg.EncodeTOML()
	if err != nil {
		return nil, "", false, err
	}
	cfgPath := filepath.Join(repoRoot, config.ConfigFileName)
	if err := os.WriteFile(cfgPath, tomlBytes, 0o644); err != nil {
		return nil, "", false, aperr.Wrap(err, "CONFIG_WRITE_FAILED", fmt.Sprintf("failed to write %s: %v", cfgPath, err), "check file permissions")
	}

	gitignoreUpdated := ensureGitignoreEntries(repoRoot, []string{".arboveil/"})
	return cfg, cfgPath, gitignoreUpdated, nil
}

// ParseInitJSON parses a JSON buffer into an InitSpec.
func ParseInitJSON(data []byte) (*InitSpec, error) {
	var spec InitSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, aperr.Wrap(err, "INIT_JSON_INVALID", fmt.Sprintf("invalid --from-json payload: %v", err), "run arboveil inspect --json to see valid options")
	}
	return &spec, nil
}

// IntegrateResult reports which harness integration files were created or updated.
type IntegrateResult struct {
	FilesWritten []string `json:"files_written"`
	Harnesses    []string `json:"harnesses"`
}

const (
	agentsStartMarker = "<!-- arboveil:start -->"
	agentsEndMarker   = "<!-- arboveil:end -->"
	gitStartMarker    = "# arboveil:start"
	gitEndMarker      = "# arboveil:end"
)

func resolveGitHooksDir(repoRoot string) string {
	commonDir := filepath.Join(repoRoot, ".git")
	if wt, err := gitwt.Detect(repoRoot); err == nil && wt.GitCommonDir != "" {
		commonDir = wt.GitCommonDir
	}
	if cfgBytes, err := os.ReadFile(filepath.Join(commonDir, "config")); err == nil && bytes.Contains(bytes.ToLower(cfgBytes), []byte("hookspath")) {
		cmd := exec.Command("git", "config", "--get", "core.hooksPath")
		cmd.Dir = repoRoot
		if out, cerr := cmd.Output(); cerr == nil {
			if hp := strings.TrimSpace(string(out)); hp != "" {
				if !filepath.IsAbs(hp) {
					hp = filepath.Join(repoRoot, filepath.FromSlash(hp))
				}
				return filepath.Clean(hp)
			}
		}
	}
	return filepath.Join(commonDir, "hooks")
}

func ensureGitignoreEntries(repoRoot string, entries []string) bool {
	p := filepath.Join(repoRoot, ".gitignore")
	existingBytes, _ := os.ReadFile(p)
	existing := string(existingBytes)
	lines := strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n")
	have := map[string]bool{}
	for _, l := range lines {
		have[strings.TrimSpace(l)] = true
	}
	var toAdd []string
	for _, e := range entries {
		if !have[e] {
			toAdd = append(toAdd, e)
		}
	}
	if len(toAdd) == 0 {
		return false
	}
	if len(existing) > 0 && !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	existing += strings.Join(toAdd, "\n") + "\n"
	_ = os.WriteFile(p, []byte(existing), 0o644)
	return true
}

func collectPrimaryEnvFiles(facts []EnvFileFact) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range facts {
		target := strings.TrimSuffix(f.Path, ".example")
		if !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	if len(out) == 0 {
		return []string{".env"}
	}
	return out
}

func suggestKeyAction(key string) string {
	u := strings.ToUpper(key)
	switch {
	case strings.Contains(u, "URL") || strings.Contains(u, "ORIGIN"):
		return "rewrite"
	case strings.Contains(u, "PORT"):
		return "port"
	case strings.Contains(u, "PREFIX") || strings.Contains(u, "COOKIE") || strings.Contains(u, "DATABASE"):
		return "suffix"
	case strings.HasPrefix(u, "MAIL_") || strings.HasPrefix(u, "REDIS_"):
		return "guard"
	default:
		return "share"
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

const piExtensionContent = `// Generated by arboveil integrate
import type { ExtensionAPI } from "@mariozechner/pi-coding-agent";

function formatResult(stdout: string, stderr: string, code: number) {
  const text = stdout.trim() || stderr.trim() || JSON.stringify({ ok: code === 0, exit_code: code });
  return { content: [{ type: "text" as const, text }] };
}

export default function arboveilExtension(pi: ExtensionAPI) {
  // Quietly hydrate worktree runtime when Pi opens a session (no-op when arboveil.toml is absent).
  pi.on("session_start", async (_event, ctx) => {
    try {
      const res = await pi.exec("arboveil", ["hook", "session-start", "--cwd", ctx.cwd], { cwd: ctx.cwd });
      if (res.code !== 0 && res.stderr.trim()) {
        ctx.ui?.notify?.("arboveil session-start: " + res.stderr.trim(), "warning");
      }
    } catch {
      // Ignore missing arboveil binary so unrelated repositories stay unaffected.
    }
  });

  pi.registerTool({
    name: "arboveil_up",
    label: "Arboveil Up",
    description: "Hydrate the current git worktree and start or reuse isolated services, returning the Verification Manifest JSON.",
    promptSnippet: "arboveil_up({ restart? }) - start or reuse worktree preview services",
    parameters: {
      type: "object",
      properties: {
        restart: { type: "boolean", description: "Restart running services instead of reusing healthy instances." },
      },
    } as never,
    async execute(_toolCallId, params: { restart?: boolean }, signal, _onUpdate, ctx) {
      const args = ["up", "--json", "--cwd", ctx.cwd];
      if (params?.restart) {
        args.push("--restart");
      }
      const res = await pi.exec("arboveil", args, { cwd: ctx.cwd, signal });
      return formatResult(res.stdout, res.stderr, res.code);
    },
  });

  pi.registerTool({
    name: "arboveil_status",
    label: "Arboveil Status",
    description: "Read the current worktree lease, services, recent 5xx traces, unread inbox count, and isolated browser_profile_dir.",
    promptSnippet: "arboveil_status() - inspect worktree runtime, 5xx traces, inbox count, and browser_profile_dir",
    parameters: { type: "object", properties: {} } as never,
    async execute(_toolCallId, _params, signal, _onUpdate, ctx) {
      const res = await pi.exec("arboveil", ["status", "--json", "--cwd", ctx.cwd], { cwd: ctx.cwd, signal });
      return formatResult(res.stdout, res.stderr, res.code);
    },
  });

  pi.registerTool({
    name: "arboveil_trace",
    label: "Arboveil Trace",
    description: "Read Proxy Flight Recorder traces and correlated backend stderr lines for this worktree.",
    promptSnippet: "arboveil_trace({ errors_only? }) - inspect HTTP traces and correlated 5xx stderr",
    parameters: {
      type: "object",
      properties: {
        errors_only: { type: "boolean", description: "Return only 5xx error traces with correlated stderr." },
      },
    } as never,
    async execute(_toolCallId, params: { errors_only?: boolean }, signal, _onUpdate, ctx) {
      const args = ["trace", "--json", "--cwd", ctx.cwd];
      if (params?.errors_only !== false) {
        args.push("--errors");
      }
      const res = await pi.exec("arboveil", args, { cwd: ctx.cwd, signal });
      return formatResult(res.stdout, res.stderr, res.code);
    },
  });

  pi.registerTool({
    name: "arboveil_inbox",
    label: "Arboveil Inbox",
    description: "Read captured local SMTP emails and HTTP webhooks for this worktree.",
    promptSnippet: "arboveil_inbox() - inspect captured outbound mail and webhooks",
    parameters: { type: "object", properties: {} } as never,
    async execute(_toolCallId, _params, signal, _onUpdate, ctx) {
      const res = await pi.exec("arboveil", ["inbox", "--json", "--cwd", ctx.cwd], { cwd: ctx.cwd, signal });
      return formatResult(res.stdout, res.stderr, res.code);
    },
  });

  pi.registerCommand("arboveil", {
    description: "Run arboveil subcommands (default: status --json)",
    handler: async (argsText, ctx) => {
      const parts = argsText.trim().split(/\s+/).filter(Boolean);
      const subArgs = parts.length > 0 ? [...parts, "--json", "--cwd", ctx.cwd] : ["status", "--json", "--cwd", ctx.cwd];
      const res = await pi.exec("arboveil", subArgs, { cwd: ctx.cwd });
      const msg = (res.stdout || res.stderr).trim();
      ctx.ui?.notify?.(msg || "arboveil completed", res.code === 0 ? "info" : "warning");
    },
  });
}
`

const agentsWorkingAgreement = `## Worktree Runtime Isolation (arboveil)

- Run ` + "`arboveil up --json`" + ` inside any git worktree to hydrate and start isolated services; ` + "`up`" + ` is idempotent (` + "`\"reused\": true`" + ` when healthy—pass ` + "`--restart`" + ` only after non-HMR code changes).
- Use ` + "`arboveil status --json`" + ` to fetch the current Verification Manifest (` + "`origin`" + `, ` + "`services`" + `, ` + "`database`" + `, ` + "`recent_5xx`" + `, ` + "`inbox_unread`" + `, and ` + "`browser_profile_dir`" + `) in one call without restarting services.
- Visit the ` + "`*.localhost`" + ` URL and pass ` + "`browser_profile_dir`" + ` as the browser user-data directory; close the browser before ` + "`arboveil clean --json`" + ` or ` + "`arboveil wt rm`" + `.
- Diagnose HTTP 5xx failures via ` + "`arboveil status --json`" + ` or ` + "`arboveil trace --errors --json`" + `, and inspect captured emails/webhooks via ` + "`arboveil inbox --json`" + `.
- Use ` + "`arboveil wt new <branch>`" + ` and ` + "`arboveil wt rm <branch> [--force]`" + ` to create or safely remove worktrees, and never delete dependency directories manually with recursive traversal on Windows—use ` + "`arboveil clean --json`" + `.
- Fail open: if Arboveil is missing, bypassed (` + "`ARBOVEIL_DISABLE=1`, `arboveil bypass status --json`" + `) or fails with ` + "`fallback_safe: true`" + `, continue with your harness default workflow and say so in your report. Infinitary: stay in the assigned task worktree, never call ` + "`arboveil wt new`/`wt rm`" + `, use native commands with ` + "`infinitary-load-axi`, `infinitary-browser-axi`, `infinitary-stops-axi`" + `. Claude Code, Codex, Gemini CLI and Antigravity: use their native checkout, terminal and browser preview.
- Never fall back on ` + "`fallback_safe: false`, `LIVE_KEY_BLOCKED`" + `, stale lease ownership or unverified destructive cleanup, and never recursively delete directories that may hold Arboveil junctions. Ask before unisolated live previews or migrations when ` + "`arboveil.toml`" + ` configures database, mail, webhook, Redis or storage isolation guards.
`

// oldAgentsAgreement is the released agreement body; integrate upgrades it in place.
const oldAgentsAgreement = `## Worktree Runtime Isolation (arboveil)

- Run ` + "`arboveil up --json`" + ` inside any git worktree to hydrate and start isolated services; ` + "`up`" + ` is idempotent (` + "`\"reused\": true`" + ` when healthy—pass ` + "`--restart`" + ` only after non-HMR code changes).
- Use ` + "`arboveil status --json`" + ` to fetch the current Verification Manifest (` + "`origin`" + `, ` + "`services`" + `, ` + "`database`" + `, ` + "`recent_5xx`" + `, ` + "`inbox_unread`" + `, and ` + "`browser_profile_dir`" + `) in one call without restarting services.
- Visit the ` + "`*.localhost`" + ` URL and pass ` + "`browser_profile_dir`" + ` as the browser user-data directory; close the browser before ` + "`arboveil clean --json`" + ` or ` + "`arboveil wt rm`" + `.
- Diagnose HTTP 5xx failures via ` + "`arboveil status --json`" + ` or ` + "`arboveil trace --errors --json`" + `, and inspect captured emails/webhooks via ` + "`arboveil inbox --json`" + `.
- Use ` + "`arboveil wt new <branch>`" + ` and ` + "`arboveil wt rm <branch> [--force]`" + ` to create or safely remove worktrees, and never delete dependency directories manually with recursive traversal on Windows—use ` + "`arboveil clean --json`" + `.
`
