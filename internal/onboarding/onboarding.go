package onboarding

import (
	"encoding/json"
	"fmt"
	"os"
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

// Inspect scans repoRoot for stacks, .env keys (masked), live-key hazards, and harness setup.
func Inspect(repoRoot string, masker *redact.Masker) (*InspectReport, error) {
	if masker == nil {
		masker = redact.NewMasker()
	}
	report := &InspectReport{
		Project:           gitwt.Slug(filepath.Base(repoRoot)),
		RepoRoot:          repoRoot,
		HasConfig:         fileExists(filepath.Join(repoRoot, config.ConfigFileName)),
		SuggestedDatabase: "none",
		SuggestedServices: map[string]config.ServiceConfig{},
		LiveKeyWarnings:   []redact.LiveKeyFinding{},
	}

	stackSet := map[string]bool{}
	pmSet := map[string]bool{}
	depSet := map[string]bool{}

	// Detect PHP / Laravel
	if fileExists(filepath.Join(repoRoot, "artisan")) || fileExists(filepath.Join(repoRoot, "composer.json")) {
		stackSet["php"] = true
		if fileExists(filepath.Join(repoRoot, "artisan")) {
			stackSet["laravel"] = true
			report.SuggestedServices["api"] = config.ServiceConfig{
				Cmd:   "php artisan serve --host=127.0.0.1 --port=${PORT}",
				Ready: "http://127.0.0.1:${PORT}/up",
				Route: "/",
			}
		}
		if fileExists(filepath.Join(repoRoot, "composer.lock")) {
			report.Lockfiles = append(report.Lockfiles, "composer.lock")
			pmSet["composer"] = true
		}
		depSet["vendor"] = true
	}

	// Detect Node / Vite / Next.js
	if pkgBytes, err := os.ReadFile(filepath.Join(repoRoot, "package.json")); err == nil {
		stackSet["node"] = true
		depSet["node_modules"] = true
		pkgStr := string(pkgBytes)
		if strings.Contains(pkgStr, `"vite"`) || fileExists(filepath.Join(repoRoot, "vite.config.ts")) || fileExists(filepath.Join(repoRoot, "vite.config.js")) {
			stackSet["vite"] = true
			report.SuggestedServices["vite"] = config.ServiceConfig{
				Cmd:   "npm run dev -- --host 127.0.0.1 --port ${PORT} --strictPort",
				Ready: "tcp://127.0.0.1:${PORT}",
				HMR:   true,
			}
		}
		if strings.Contains(pkgStr, `"next"`) {
			stackSet["nextjs"] = true
			report.SuggestedServices["web"] = config.ServiceConfig{
				Cmd:   "npm run dev -- --hostname 127.0.0.1 --port ${PORT}",
				Ready: "http://127.0.0.1:${PORT}",
				Route: "/",
			}
		} else if _, hasAPI := report.SuggestedServices["api"]; !hasAPI {
			if _, hasWeb := report.SuggestedServices["web"]; !hasWeb {
				report.SuggestedServices["app"] = config.ServiceConfig{
					Cmd:   "npm start",
					Ready: "http://127.0.0.1:${PORT}/health",
					Route: "/",
				}
			}
		}
	}

	for _, lf := range []struct {
		file string
		pm   string
	}{
		{"pnpm-lock.yaml", "pnpm"},
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
		{"package-lock.json", "npm"},
		{"yarn.lock", "yarn"},
		{"uv.lock", "uv"},
	} {
		if fileExists(filepath.Join(repoRoot, lf.file)) {
			report.Lockfiles = append(report.Lockfiles, lf.file)
			pmSet[lf.pm] = true
			if lf.pm == "uv" {
				stackSet["python"] = true
			}
		}
	}

	// Scan common .env locations (root, frontend, backend, api, web)
	envCandidates := []string{
		".env", ".env.example",
		"frontend/.env", "frontend/.env.example",
		"backend/.env", "backend/.env.example",
		"web/.env", "web/.env.example",
	}
	for _, rel := range envCandidates {
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		doc := envfile.Parse(string(b))
		ef := EnvFileFact{
			Path:      rel,
			IsExample: strings.HasSuffix(rel, ".example"),
		}
		for _, k := range doc.Keys() {
			v, _ := doc.Get(k)
			masker.AddEnv(k, v)
			sens := redact.IsSensitiveKey(k)
			pattern, isLive := redact.DetectLiveKey(v)
			if isLive {
				report.LiveKeyWarnings = append(report.LiveKeyWarnings, redact.LiveKeyFinding{
					File:    rel,
					Key:     k,
					Pattern: pattern,
					Masked:  redact.MaskValue(v),
				})
			}
			// Infer DB mode from DB_CONNECTION / DATABASE_URL
			upperK := strings.ToUpper(k)
			lowerV := strings.ToLower(v)
			if upperK == "DB_CONNECTION" || upperK == "DATABASE_URL" {
				switch {
				case strings.Contains(lowerV, "sqlite"):
					report.SuggestedDatabase = "sqlite-backup"
				case strings.Contains(lowerV, "pgsql") || strings.Contains(lowerV, "postgres"):
					report.SuggestedDatabase = "pg-template"
				case strings.Contains(lowerV, "mysql") || strings.Contains(lowerV, "mariadb"):
					report.SuggestedDatabase = "mysql"
				}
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

	// Also detect SQLite file directly if no DB_CONNECTION was set.
	if report.SuggestedDatabase == "none" {
		for _, sq := range []string{"database/database.sqlite", "data/app.sqlite", "dev.db"} {
			if fileExists(filepath.Join(repoRoot, filepath.FromSlash(sq))) {
				report.SuggestedDatabase = "sqlite-backup"
				break
			}
		}
	}

	// Detect existing harnesses
	if fileExists(filepath.Join(repoRoot, "AGENTS.md")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "agents-md")
	}
	if fileExists(filepath.Join(repoRoot, ".agents", "skills", "arboveil", "SKILL.md")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "arboveil-skill")
	}
	if fileExists(filepath.Join(repoRoot, ".claude", "settings.json")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "claude-code")
	}
	if fileExists(filepath.Join(repoRoot, ".pi", "extensions")) {
		report.DetectedHarnesses = append(report.DetectedHarnesses, "pi")
	}

	report.Stacks = sortedKeys(stackSet)
	report.PackageManagers = sortedKeys(pmSet)
	report.DepPaths = sortedKeys(depSet)

	// Build 2-3 Prompt-to-Setup questions for ambiguous choices.
	report.Questions = []Question{
		{
			ID:          "database_mode",
			Prompt:      "How should arboveil isolate databases across parallel worktrees?",
			Options:     []string{"sqlite-backup", "pg-template", "mysql", "none"},
			Recommended: report.SuggestedDatabase,
		},
		{
			ID:          "deps_strategy",
			Prompt:      "Which dependency isolation strategy should arboveil use?",
			Options:     []string{"auto", "hash-pool", "store", "cow", "install", "none"},
			Recommended: "auto",
		},
		{
			ID:          "env_policy",
			Prompt:      "How should unlisted .env keys be handled when hydrating a worktree?",
			Options:     []string{"copy-safe", "template-only", "strict"},
			Recommended: "copy-safe",
		},
	}

	return report, nil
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
)

// Integrate generates universal agent skill and working-agreement files (.agents/skills/arboveil/SKILL.md and AGENTS.md).
func Integrate(repoRoot string, harnesses []string) (*IntegrateResult, error) {
	if len(harnesses) == 0 {
		harnesses = []string{"universal"}
	}
	res := &IntegrateResult{Harnesses: harnesses}

	for _, h := range harnesses {
		switch strings.ToLower(strings.TrimSpace(h)) {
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
			piSrc := `// Generated by arboveil integrate
export const name = "arboveil";
export const hydrateCommand = ["arboveil", "hydrate", "--json"];
export const upCommand = ["arboveil", "up", "--json"];
export const cleanCommand = ["arboveil", "clean", "--json"];
`
			if err := os.WriteFile(piPath, []byte(piSrc), 0o644); err != nil {
				return nil, err
			}
			res.FilesWritten = append(res.FilesWritten, ".pi/extensions/arboveil.ts")
		default:
			return nil, aperr.New("UNKNOWN_HARNESS", fmt.Sprintf("unsupported harness %q", h), "use --harnesses universal,claude,pi")
		}
	}
	return res, nil
}

// mergeClaudeSettings preserves existing .claude/settings.json keys and hooks, adding arboveil
// hooks in Claude Code's nested matcher/hooks/type:"command" shape on SessionStart (post-create)
// and WorktreeRemove without hijacking WorktreeCreate's stdout path contract.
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

	upsertClaudeHookEvent(hooksMap, "SessionStart", "arboveil hydrate --json >&2")
	upsertClaudeHookEvent(hooksMap, "WorktreeRemove", "arboveil clean --json >&2")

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

const skillMDContent = `---
name: arboveil
description: Isolate git worktree runtimes with arboveil (*.localhost origins, supervised processes, safe dependencies, golden DB clones, local mail/webhook inbox, and 5xx tracing).
---

# arboveil Worktree Runtime

Use ` + "`arboveil`" + ` inside any git worktree to obtain an isolated local preview environment without port, cookie, database, or dependency collisions:

1. **First-time repository setup**:
   - Run ` + "`arboveil inspect --json`" + ` to inspect stacks, ` + "`.env`" + ` keys, and open questions.
   - Run ` + "`arboveil init --from-json <answers.json> --json`" + ` (or ` + "`arboveil init --defaults --json`" + `).
   - Run ` + "`arboveil doctor --json`" + ` to verify configuration and runtime safety.
2. **Worktree boot & verification**:
   - Run ` + "`arboveil up --json`" + ` to hydrate the worktree, start declared services inside an OS-enforced process group/Job Object, wait for readiness probes, and receive the Ready Verification Manifest (` + "`origin`" + `, ` + "`services`" + `, ` + "`database`" + `, ` + "`inbox_url`" + `).
   - Visit the worktree's isolated ` + "`*.localhost`" + ` URL rather than raw ` + "`localhost:<port>`" + `.
   - On HTTP 500 errors, run ` + "`arboveil trace --errors --json`" + ` to retrieve the response snippet and correlated backend stderr lines in one call.
   - Inspect captured outbound emails and webhooks with ` + "`arboveil inbox --json`" + `.
   - Reset the isolated database to its golden snapshot anytime with ` + "`arboveil db reset --json`" + `.
3. **Teardown**:
   - Run ` + "`arboveil down --json`" + ` to stop services, or ` + "`arboveil clean --json`" + ` to tear down processes, ephemeral DBs, and safe dependency links.
`

const agentsWorkingAgreement = `## Worktree Runtime Isolation (arboveil)

- Always run ` + "`arboveil up --json`" + ` (or ` + "`arboveil hydrate --json`" + `) before booting or verifying services inside a git worktree.
- Use the ` + "`*.localhost`" + ` URL returned by ` + "`arboveil up --json`" + ` instead of hardcoded ` + "`localhost:<port>`" + ` ports.
- Diagnose HTTP 5xx failures via ` + "`arboveil trace --errors --json`" + ` and check captured emails/webhooks via ` + "`arboveil inbox --json`" + `.
- Never delete worktree dependency directories manually with recursive traversal on Windows; use ` + "`arboveil clean --json`" + `.
`
