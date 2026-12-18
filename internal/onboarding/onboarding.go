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

	// Detect existing harnesses.
	if fileExists(filepath.Join(repoRoot, "AGENTS.md")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "agents-md")
	}
	if fileExists(filepath.Join(repoRoot, ".agents", "skills", "arboveil", "SKILL.md")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "arboveil-skill")
	}
	if fileExists(filepath.Join(repoRoot, ".claude", "settings.json")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "claude-code")
	}
	if fileExists(filepath.Join(repoRoot, ".pi", "extensions", "arboveil.ts")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "pi")
	}
	if hasGitPostCheckoutHook(repoRoot) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "git")
	}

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

// Integrate generates universal agent skill, AGENTS.md, Claude Code hooks, Pi extension, and Git post-checkout hook.
func Integrate(repoRoot string, harnesses []string) (*IntegrateResult, error) {
	if len(harnesses) == 0 {
		harnesses = []string{"universal"}
	}
	var expanded []string
	seen := map[string]bool{}
	for _, raw := range harnesses {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if name == "all" {
			for _, allName := range []string{"universal", "claude", "pi", "git"} {
				if !seen[allName] {
					seen[allName] = true
					expanded = append(expanded, allName)
				}
			}
			continue
		}
		if !seen[name] {
			seen[name] = true
			expanded = append(expanded, name)
		}
	}
	if len(expanded) == 0 {
		expanded = []string{"universal"}
	}
	res := &IntegrateResult{Harnesses: expanded}

	for _, h := range expanded {
		switch h {
		case "universal", "agents", "infinitary", "codex":
			skillPath := filepath.Join(repoRoot, ".agents", "skills", "arboveil", "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(skillPath, []byte(skillMDContent), 0o644); err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, ".agents/skills/arboveil/SKILL.md")

			agentsPath := filepath.Join(repoRoot, "AGENTS.md")
			if err := upsertMarkedBlock(agentsPath, agentsStartMarker, agentsEndMarker, agentsWorkingAgreement); err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, "AGENTS.md")
		case "claude":
			claudePath := filepath.Join(repoRoot, ".claude", "settings.json")
			if err := mergeClaudeSettings(claudePath); err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, ".claude/settings.json")
		case "pi":
			piPath := filepath.Join(repoRoot, ".pi", "extensions", "arboveil.ts")
			if err := os.MkdirAll(filepath.Dir(piPath), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(piPath, []byte(piExtensionContent), 0o644); err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, ".pi/extensions/arboveil.ts")
		case "git":
			writtenPath, err := integrateGitPostCheckout(repoRoot)
			if err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, writtenPath)
		default:
			return nil, aperr.New("UNKNOWN_HARNESS", fmt.Sprintf("unsupported harness %q", h), "use --harnesses universal,claude,pi,git")
		}
	}
	return res, nil
}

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

func hasGitPostCheckoutHook(repoRoot string) bool {
	hookPath := filepath.Join(resolveGitHooksDir(repoRoot), "post-checkout")
	b, err := os.ReadFile(hookPath)
	if err != nil {
		return false
	}
	return strings.Contains(string(b), "arboveil hook post-checkout")
}

func integrateGitPostCheckout(repoRoot string) (string, error) {
	hooksDir := resolveGitHooksDir(repoRoot)
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return "", err
	}
	hookPath := filepath.Join(hooksDir, "post-checkout")
	if _, err := os.Stat(hookPath); os.IsNotExist(err) {
		if err := os.WriteFile(hookPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
			return "", err
		}
	}
	hookBody := "if command -v arboveil >/dev/null 2>&1; then\n  arboveil hook post-checkout \"$@\"\nfi"
	if err := upsertMarkedBlock(hookPath, gitStartMarker, gitEndMarker, hookBody); err != nil {
		return "", err
	}
	_ = os.Chmod(hookPath, 0o755)
	if rel, err := filepath.Rel(repoRoot, hookPath); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel), nil
	}
	return filepath.ToSlash(hookPath), nil
}

// mergeClaudeSettings preserves existing .claude/settings.json keys and hooks, adding arboveil
// quiet hook subcommands on SessionStart (post-create) and WorktreeRemove without hijacking WorktreeCreate's stdout path contract.
func mergeClaudeSettings(claudePath string) error {
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o755); err != nil {
		return err
	}
	root := map[string]any{}
	if existingBytes, err := os.ReadFile(claudePath); err == nil && len(strings.TrimSpace(string(existingBytes))) > 0 {
		if err := json.Unmarshal(existingBytes, &root); err != nil {
			return aperr.Wrap(err, "CLAUDE_SETTINGS_INVALID",
				fmt.Sprintf("existing %s is not valid JSON: %v", claudePath, err),
				"fix JSON syntax in .claude/settings.json before running arboveil integrate")
		}
	}

	hooksMap, ok := root["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		hooksMap = map[string]any{}
		root["hooks"] = hooksMap
	}

	upsertClaudeHookEvent(hooksMap, "SessionStart", "arboveil hook session-start")
	upsertClaudeHookEvent(hooksMap, "WorktreeRemove", "arboveil hook worktree-remove")

	b, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(claudePath, append(b, '\n'), 0o644)
}

func upsertClaudeHookEvent(hooksMap map[string]any, eventName, command string) {
	entry := map[string]any{
		"matcher": "",
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": command,
			},
		},
	}

	var existing []any
	if raw, ok := hooksMap[eventName].([]any); ok {
		for _, item := range raw {
			if containsArboveilCommand(item) {
				continue
			}
			existing = append(existing, item)
		}
	}
	hooksMap[eventName] = append(existing, entry)
}

func containsArboveilCommand(item any) bool {
	m, ok := item.(map[string]any)
	if !ok {
		return false
	}
	if cmd, ok := m["command"].(string); ok && strings.Contains(cmd, "arboveil ") {
		return true
	}
	if nested, ok := m["hooks"].([]any); ok {
		for _, h := range nested {
			if hm, ok := h.(map[string]any); ok {
				if cmd, ok := hm["command"].(string); ok && strings.Contains(cmd, "arboveil ") {
					return true
				}
			}
		}
	}
	return false
}

func upsertMarkedBlock(path, startMarker, endMarker, body string) error {
	block := startMarker + "\n" + strings.TrimSpace(body) + "\n" + endMarker + "\n"
	existingBytes, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return os.WriteFile(path, []byte(block), 0o644)
		}
		return err
	}
	existing := string(existingBytes)
	startIdx := strings.Index(existing, startMarker)
	endIdx := strings.Index(existing, endMarker)
	if startIdx >= 0 && endIdx > startIdx {
		endIdx += len(endMarker)
		if endIdx < len(existing) && existing[endIdx] == '\n' {
			endIdx++
		}
		updated := existing[:startIdx] + block + existing[endIdx:]
		return os.WriteFile(path, []byte(updated), 0o644)
	}
	if len(existing) > 0 && !strings.HasSuffix(existing, "\n") {
		existing += "\n"
	}
	if len(existing) > 0 {
		existing += "\n"
	}
	return os.WriteFile(path, []byte(existing+block), 0o644)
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

const skillMDContent = `---
name: arboveil
description: Isolate git worktree runtimes with arboveil (*.localhost origins, supervised processes, safe dependencies, golden DB clones, local mail/webhook inbox, and 5xx tracing).
---

# arboveil Worktree Runtime

Use ` + "`arboveil`" + ` inside any git worktree to obtain an isolated local preview environment without port, cookie, database, or dependency collisions:

1. **First-time repository setup**:
   - Run ` + "`arboveil inspect --json`" + ` to inspect stacks, monorepo ` + "`.env`" + ` files, and genuine onboarding ambiguities.
   - Run ` + "`arboveil init --from-json <answers.json> --json`" + ` (or ` + "`arboveil init --defaults --json`" + `).
   - Run ` + "`arboveil integrate --harnesses universal,claude,pi,git --json`" + ` to install agent agreements and hooks.
   - Run ` + "`arboveil doctor --json`" + ` to verify configuration, junction writes, hook JSON, database connectivity, and runtime safety.
2. **Worktree creation & boot**:
   - Create and hydrate a new worktree in one call with ` + "`arboveil wt new <branch> --json`" + `.
   - Run ` + "`arboveil up --json`" + ` to hydrate and start services, or reuse healthy running services idempotently (` + "`\"reused\": true`" + `). Pass ` + "`--restart`" + ` after editing code that does not hot-reload.
   - Run ` + "`arboveil status --json`" + ` to read the active lease, services, recent 5xx traces, unread inbox count, and isolated ` + "`browser_profile_dir`" + ` in a single call without starting services.
   - Visit the worktree's isolated ` + "`*.localhost`" + ` URL rather than raw ` + "`localhost:<port>`" + `, and pass ` + "`browser_profile_dir`" + ` as your browser user-data directory so parallel agents keep isolated cookies and storage (close the browser before teardown).
   - On HTTP 500 errors, check ` + "`arboveil status --json`" + ` or ` + "`arboveil trace --errors --json`" + ` for the response snippet and correlated backend stderr lines.
   - Inspect captured outbound emails and webhooks with ` + "`arboveil inbox --json`" + `.
   - Reset the isolated database to its golden snapshot anytime with ` + "`arboveil db reset --json`" + `.
3. **Teardown**:
   - Run ` + "`arboveil down --json`" + ` to stop services, or ` + "`arboveil clean --json`" + ` to tear down processes, ephemeral DBs, and safe dependency links.
   - Run ` + "`arboveil wt rm <branch> --json`" + ` to clean runtime state and remove a worktree safely (refuses if uncommitted or unpushed commits exist unless ` + "`--force`" + ` is passed).
4. **JSON output schemas**:
   - Every ` + "`arboveil <command> --json`" + ` response conforms to a standalone JSON Schema (Draft 2020-12) at ` + "`docs/schemas/<command>.schema.json`" + ` (e.g. ` + "`docs/schemas/up.schema.json`" + `, ` + "`docs/schemas/status.schema.json`" + `, ` + "`docs/schemas/wt-new.schema.json`" + `).
   - Structured ` + "`{ok, code, reason, fix_command}`" + ` errors conform to ` + "`docs/schemas/error.schema.json`" + ` (with optional ` + "`details`" + `).
   - For external repositories without a local ` + "`docs/schemas/`" + ` directory, reference ` + "`https://github.com/niks0501/arboveil/tree/main/docs/schemas`" + `.
`

const agentsWorkingAgreement = `## Worktree Runtime Isolation (arboveil)

- Run ` + "`arboveil up --json`" + ` inside any git worktree to hydrate and start isolated services; ` + "`up`" + ` is idempotent (` + "`\"reused\": true`" + ` when healthy—pass ` + "`--restart`" + ` only after non-HMR code changes).
- Use ` + "`arboveil status --json`" + ` to fetch the current Verification Manifest (` + "`origin`" + `, ` + "`services`" + `, ` + "`database`" + `, ` + "`recent_5xx`" + `, ` + "`inbox_unread`" + `, and ` + "`browser_profile_dir`" + `) in one call without restarting services.
- Visit the ` + "`*.localhost`" + ` URL and pass ` + "`browser_profile_dir`" + ` as the browser user-data directory; close the browser before ` + "`arboveil clean --json`" + ` or ` + "`arboveil wt rm`" + `.
- Diagnose HTTP 5xx failures via ` + "`arboveil status --json`" + ` or ` + "`arboveil trace --errors --json`" + `, and inspect captured emails/webhooks via ` + "`arboveil inbox --json`" + `.
- Use ` + "`arboveil wt new <branch>`" + ` and ` + "`arboveil wt rm <branch> [--force]`" + ` to create or safely remove worktrees, and never delete dependency directories manually with recursive traversal on Windows—use ` + "`arboveil clean --json`" + `.
`
