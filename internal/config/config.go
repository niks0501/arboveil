package config

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
)

const (
	ConfigFileName   = "arboveil.toml"
	DefaultProxyPort = 1355
	SchemaVersion    = 2
)

// Config represents arboveil.toml (vNext schema version = 2).
type Config struct {
	IdleSleep string                   `toml:"idle_sleep,omitempty" json:"idle_sleep"`
	Version   int                      `toml:"version" json:"version"`
	Project   string                   `toml:"project" json:"project"`
	Proxy     ProxyConfig              `toml:"proxy,omitempty" json:"proxy"`
	Env       EnvConfig                `toml:"env" json:"env"`
	Services  map[string]ServiceConfig `toml:"services,omitempty" json:"services"`
	Deps      DepsConfig               `toml:"deps" json:"deps"`
	Database  DatabaseConfig           `toml:"database" json:"database"`
	Guard     GuardConfig              `toml:"guard" json:"guard"`
	Hooks     HooksConfig              `toml:"hooks,omitempty" json:"hooks"`
	// SharedServices are backing services every worktree uses one copy of.
	SharedServices map[string]SharedServiceConfig `toml:"shared_services,omitempty" json:"shared_services,omitempty"`
}

// SharedServiceConfig is one [shared_services.<name>] table.
type SharedServiceConfig struct {
	Ready string `toml:"ready" json:"ready"` // tcp://host:port | http://...
	// StartCmd runs in the main checkout when Ready does not answer. Nothing stops what it starts.
	StartCmd string `toml:"start_cmd,omitempty" json:"start_cmd,omitempty"`
}

// HasSharedStartCmd reports whether setup may have to start a shared service.
func (c *Config) HasSharedStartCmd() bool {
	for _, s := range c.SharedServices {
		if s.StartCmd != "" {
			return true
		}
	}
	return false
}

type ProxyConfig struct {
	Port int `toml:"port,omitempty" json:"port"`
}

type EnvConfig struct {
	Files         []string          `toml:"files" json:"files"`
	DefaultPolicy string            `toml:"default_policy" json:"default_policy"` // copy-safe | template-only | strict
	Share         []string          `toml:"share,omitempty" json:"share"`
	Rewrite       map[string]string `toml:"rewrite,omitempty" json:"rewrite"`
	Suffix        []string          `toml:"suffix,omitempty" json:"suffix"`
	Ports         map[string]int    `toml:"ports,omitempty" json:"ports"`
	// CopyFiles are gitignore-style patterns naming gitignored files to copy from the main checkout.
	CopyFiles []string `toml:"copy_files,omitempty" json:"copy_files,omitempty"`
}

type ServiceConfig struct {
	Cmd   string `toml:"cmd" json:"cmd"`
	Cwd   string `toml:"cwd,omitempty" json:"cwd,omitempty"`
	Ready string `toml:"ready,omitempty" json:"ready,omitempty"` // http://... | tcp://... | regex:...
	Route string `toml:"route,omitempty" json:"route,omitempty"` // "/" | "/api" | ""
	HMR   bool   `toml:"hmr,omitempty" json:"hmr,omitempty"`
	// HMRPaths are path prefixes the proxy sends to this service before any other routing rule.
	HMRPaths  []string          `toml:"hmr_paths,omitempty" json:"hmr_paths,omitempty"`
	Env       map[string]string `toml:"env,omitempty" json:"env,omitempty"`
	DependsOn []string          `toml:"depends_on,omitempty" json:"depends_on,omitempty"`
}

type DepsConfig struct {
	Strategy      string            `toml:"strategy" json:"strategy"` // auto | store | cow | hash-pool | install | none
	Paths         []string          `toml:"paths,omitempty" json:"paths"`
	Lockfiles     []string          `toml:"lockfiles,omitempty" json:"lockfiles"`
	MutableCaches []string          `toml:"mutable_caches,omitempty" json:"mutable_caches,omitempty"`
	InstallCmd    map[string]string `toml:"install_cmd,omitempty" json:"install_cmd,omitempty"`
	// MutableEntries are node_modules package folders each worktree gets a writable copy of.
	MutableEntries []string `toml:"mutable_entries,omitempty" json:"mutable_entries,omitempty"`
}

type DatabaseConfig struct {
	Mode       string `toml:"mode" json:"mode"` // none | sqlite-backup | pg-template | mysql
	EnvKey     string `toml:"env_key,omitempty" json:"env_key,omitempty"`
	GoldenPath string `toml:"golden_path,omitempty" json:"golden_path,omitempty"` // for sqlite-backup
	DSN        string `toml:"dsn,omitempty" json:"dsn,omitempty"`                 // optional override; otherwise read from .env
	MigrateCmd string `toml:"migrate_cmd,omitempty" json:"migrate_cmd,omitempty"`
	// TemplateSource is what a new database starts from: auto (also when empty), migrate or base.
	TemplateSource string `toml:"template_source,omitempty" json:"template_source,omitempty"`
	// SchemaPaths are extra files and directories, relative to the worktree, that change the schema.
	SchemaPaths []string `toml:"schema_paths,omitempty" json:"schema_paths,omitempty"`
}

type GuardConfig struct {
	MailSink     bool `toml:"mail_sink" json:"mail_sink"`
	WebhookSink  bool `toml:"webhook_sink" json:"webhook_sink"`
	RedisIsolate bool `toml:"redis_isolate" json:"redis_isolate"`
	// RedisMode is auto (numbered databases, then key prefixes), db or prefix.
	RedisMode      string `toml:"redis_mode,omitempty" json:"redis_mode,omitempty"`
	StorageIsolate bool   `toml:"storage_isolate" json:"storage_isolate"`
	BlockLiveKeys  bool   `toml:"block_live_keys" json:"block_live_keys"`
}

type HooksConfig struct {
	PostHydrate []string `toml:"post_hydrate,omitempty" json:"post_hydrate,omitempty"`
	PreClean    []string `toml:"pre_clean,omitempty" json:"pre_clean,omitempty"`
}

// DefaultHome returns the arboveil state directory, respecting ARBOVEIL_HOME for isolated test homes.
func DefaultHome() (string, error) {
	if h := strings.TrimSpace(os.Getenv("ARBOVEIL_HOME")); h != "" {
		return gitwt.NormalizePath(h), nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", aperr.Wrap(err, "HOME_DIR_ERROR", "failed to resolve user home directory", "set ARBOVEIL_HOME")
	}
	return gitwt.NormalizePath(filepath.Join(userHome, ".arboveil")), nil
}

// Load reads and validates arboveil.toml from worktreePath or falls back to mainRepoPath.
func Load(worktreePath, mainRepoPath, explicitPath string) (*Config, string, error) {
	candidates := []string{}
	if explicitPath != "" {
		candidates = append(candidates, explicitPath)
	} else {
		if worktreePath != "" {
			candidates = append(candidates, filepath.Join(worktreePath, ConfigFileName))
		}
		if mainRepoPath != "" && worktreePath != mainRepoPath {
			candidates = append(candidates, filepath.Join(mainRepoPath, ConfigFileName))
		}
	}

	var configPath string
	var data []byte
	var readErr error
	for _, c := range candidates {
		b, err := os.ReadFile(c)
		if err == nil {
			configPath = c
			data = b
			readErr = nil
			break
		}
		readErr = err
	}
	if configPath == "" {
		return nil, "", aperr.Wrap(readErr, "CONFIG_NOT_FOUND",
			"arboveil.toml not found in worktree or main repository",
			"arboveil inspect --json && arboveil init --defaults --json")
	}

	cfg := &Config{}
	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, configPath, aperr.Wrap(err, "CONFIG_PARSE_ERROR",
			fmt.Sprintf("failed to parse %s: %v", ConfigFileName, err),
			"arboveil doctor --json")
	}

	cfg.ApplyDefaults(filepath.Base(mainRepoPath))
	if err := cfg.Validate(); err != nil {
		return nil, configPath, err
	}
	return cfg, configPath, nil
}

// ApplyDefaults fills omitted optional fields with safe v0.1 defaults.
func (c *Config) ApplyDefaults(defaultProject string) {
	if c.IdleSleep == "" {
		c.IdleSleep = "15m"
	}
	if c.Version == 0 {
		c.Version = SchemaVersion
	}
	if strings.TrimSpace(c.Project) == "" {
		c.Project = gitwt.Slug(defaultProject)
	} else {
		c.Project = gitwt.Slug(c.Project)
	}
	if c.Proxy.Port <= 0 {
		c.Proxy.Port = DefaultProxyPort
	}
	if c.Env.DefaultPolicy == "" {
		c.Env.DefaultPolicy = "copy-safe"
	}
	if c.Env.Rewrite == nil {
		c.Env.Rewrite = map[string]string{}
	}
	if c.Env.Ports == nil {
		c.Env.Ports = map[string]int{}
	}
	if c.Deps.Strategy == "" {
		c.Deps.Strategy = "auto"
	}
	c.Database.Mode = DatabaseMode(c.Database.Mode)
	if c.Database.Mode == "" {
		c.Database.Mode = "none"
	}
	if c.Database.EnvKey == "" && c.Database.Mode != "none" {
		c.Database.EnvKey = "DB_DATABASE"
	}
	if c.Services == nil {
		c.Services = map[string]ServiceConfig{}
	}
	if c.Guard.RedisMode == "" {
		c.Guard.RedisMode = "auto"
	}
}

// Validate checks schema invariants and returns a self-healing error on misconfiguration.
func (c *Config) Validate() error {
	if v, e := time.ParseDuration(c.IdleSleep); c.IdleSleep != "" && (e != nil || v < 0) {
		return aperr.New("INVALID_IDLE_SLEEP", "idle_sleep must be a nonnegative duration", `set idle_sleep = "15m" or "0"`)
	}
	if c.Version != 1 && c.Version != 2 {
		return aperr.New("CONFIG_INVALID_VERSION",
			fmt.Sprintf("unsupported arboveil.toml version %d (expected 2)", c.Version),
			"set version = 2 in arboveil.toml")
	}
	if c.Proxy.Port < 1 || c.Proxy.Port > 65535 {
		return aperr.New("CONFIG_INVALID_PROXY_PORT",
			fmt.Sprintf("proxy port %d out of range 1..65535", c.Proxy.Port),
			"set [proxy] port = 1355 in arboveil.toml")
	}
	switch c.Env.DefaultPolicy {
	case "copy-safe", "template-only", "strict":
	default:
		return aperr.New("CONFIG_INVALID_ENV_POLICY",
			fmt.Sprintf("invalid env.default_policy %q (must be copy-safe, template-only, or strict)", c.Env.DefaultPolicy),
			"set default_policy = \"copy-safe\" in arboveil.toml")
	}
	switch c.Deps.Strategy {
	case "auto", "store", "cow", "hash-pool", "install", "none":
	default:
		return aperr.New("CONFIG_INVALID_DEPS_STRATEGY",
			fmt.Sprintf("invalid deps.strategy %q (must be auto, store, cow, hash-pool, install, or none)", c.Deps.Strategy),
			"set strategy = \"auto\" in arboveil.toml")
	}
	switch c.Guard.RedisMode {
	case "", "auto", "db", "prefix":
	default:
		return aperr.New("CONFIG_INVALID_REDIS_MODE",
			fmt.Sprintf("invalid guard.redis_mode %q (must be auto, db, or prefix)", c.Guard.RedisMode),
			"set redis_mode = \"auto\" under [guard] in arboveil.toml")
	}
	switch c.Database.Mode {
	case "none", "sqlite-backup", "pg-template", "mysql", "mysql-pool", "mysql-schema":
	default:
		return aperr.New("CONFIG_INVALID_DB_MODE",
			fmt.Sprintf("invalid database.mode %q (must be none, sqlite-backup, pg-template, or mysql)", c.Database.Mode),
			"set mode = \"sqlite-backup\" or \"none\" in arboveil.toml")
	}
	if strings.EqualFold(c.Database.EnvKey, "SHADOW_DATABASE_URL") {
		return aperr.New("CONFIG_INVALID_ENV_KEY",
			"database.env_key cannot be SHADOW_DATABASE_URL, which names a database that migrations empty",
			"set env_key to the variable your application reads, such as DATABASE_URL")
	}
	switch c.Database.TemplateSource {
	case "", "auto", "migrate", "base":
	default:
		return aperr.New("CONFIG_INVALID_TEMPLATE_SOURCE",
			fmt.Sprintf("invalid database.template_source %q (must be auto, migrate, or base)", c.Database.TemplateSource),
			"set template_source = \"auto\" under [database] in arboveil.toml")
	}
	for _, p := range c.Database.SchemaPaths {
		if !filepath.IsLocal(filepath.FromSlash(p)) {
			return aperr.New("CONFIG_INVALID_SCHEMA_PATH",
				fmt.Sprintf("database.schema_paths entry %q must be a path inside the worktree", p),
				"use relative paths in [database] schema_paths in arboveil.toml")
		}
	}
	for _, p := range c.Env.CopyFiles {
		if strings.TrimSpace(p) == "" || strings.Contains(p, "\\") || slices.Contains(strings.Split(strings.TrimPrefix(p, "!"), "/"), "..") {
			return aperr.New("CONFIG_INVALID_COPY_PATTERN",
				fmt.Sprintf("env.copy_files entry %q must be a /-separated pattern inside the repository", p),
				"use gitignore-style patterns such as \"certs/*.pem\" under [env] copy_files in arboveil.toml")
		}
	}
	for _, e := range c.Deps.MutableEntries {
		parts := strings.Split(e, "/")
		if !filepath.IsLocal(filepath.FromSlash(e)) || len(parts) > 2 || len(parts) == 2 && !strings.HasPrefix(e, "@") {
			return aperr.New("CONFIG_INVALID_MUTABLE_ENTRY",
				fmt.Sprintf("deps.mutable_entries entry %q must name a node_modules package folder", e),
				"use names such as \".prisma\" or \"@scope/package\" under [deps] mutable_entries in arboveil.toml")
		}
	}
	for name, svc := range c.SharedServices {
		if !validSharedProbe(svc.Ready) {
			return aperr.New("CONFIG_INVALID_SHARED_SERVICE",
				fmt.Sprintf("shared service %q needs a tcp://host:port or http:// ready probe", name),
				fmt.Sprintf("set ready = \"tcp://127.0.0.1:5432\" under [shared_services.%s] in arboveil.toml", name))
		}
	}
	for name, svc := range c.Services {
		if strings.TrimSpace(svc.Cmd) == "" {
			return aperr.New("CONFIG_INVALID_SERVICE",
				fmt.Sprintf("service %q is missing cmd", name),
				fmt.Sprintf("add cmd = \"...\" under [services.%s] in arboveil.toml", name))
		}
		for _, p := range svc.HMRPaths {
			// "/" would take every request, and a query or fragment never matches a path.
			if !strings.HasPrefix(p, "/") || strings.Trim(p, "/") == "" || strings.ContainsAny(p, "?#") {
				return aperr.New("CONFIG_INVALID_HMR_PATH",
					fmt.Sprintf("service %q has hmr_paths entry %q, which is not a path prefix below /", name, p),
					fmt.Sprintf("set hmr_paths = [\"/_next/webpack-hmr\"] under [services.%s] in arboveil.toml", name))
			}
		}
		for _, dep := range svc.DependsOn {
			if _, ok := c.Services[dep]; !ok {
				return aperr.New("CONFIG_INVALID_SERVICE_DEPENDENCY",
					fmt.Sprintf("service %q depends on unknown service %q", name, dep),
					fmt.Sprintf("define [services.%s] or remove it from depends_on", dep))
			}
		}
	}
	return nil
}

func validSharedProbe(probe string) bool {
	u, err := url.Parse(probe)
	if err != nil || u.Hostname() == "" {
		return false
	}
	switch u.Scheme {
	case "http":
		return true
	case "tcp":
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		return err == nil && n != 0
	}
	return false
}

// ServiceOrder returns service names in topological dependency order (with deterministic alphabetical tie-breaking).
func (c *Config) ServiceOrder() ([]string, error) {
	names := make([]string, 0, len(c.Services))
	for name := range c.Services {
		names = append(names, name)
	}
	sort.Strings(names)

	state := make(map[string]int, len(names)) // 0=unvisited, 1=visiting, 2=done
	var order []string
	var visit func(string) error
	visit = func(name string) error {
		if state[name] == 2 {
			return nil
		}
		if state[name] == 1 {
			return aperr.New("CONFIG_SERVICE_CYCLE",
				fmt.Sprintf("cyclic service dependency involving %q", name),
				"remove circular depends_on entries in arboveil.toml")
		}
		state[name] = 1
		deps := append([]string(nil), c.Services[name].DependsOn...)
		sort.Strings(deps)
		for _, d := range deps {
			if err := visit(d); err != nil {
				return err
			}
		}
		state[name] = 2
		order = append(order, name)
		return nil
	}
	for _, n := range names {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// EncodeTOML serializes the config cleanly into arboveil.toml format.
func (c *Config) EncodeTOML() ([]byte, error) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// MachinePort keeps legacy project ports as a bootstrap fallback only.
func MachinePort(home string, fallback int) (int, error) {
	var machine struct {
		Proxy ProxyConfig `toml:"proxy"`
	}
	if raw, ok := os.LookupEnv("ARBOVEIL_PROXY_PORT"); ok {
		p, err := strconv.Atoi(raw)
		if err != nil || p < 1 || p > 65535 {
			return 0, fmt.Errorf("ARBOVEIL_PROXY_PORT must be 1..65535")
		}
		return p, nil
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &machine); err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if machine.Proxy.Port != 0 {
		fallback = machine.Proxy.Port
	}
	if fallback < 1 || fallback > 65535 {
		return 0, fmt.Errorf("machine proxy port must be 1..65535")
	}
	return fallback, nil
}

// MaxActivePreviews is how many previews this computer keeps running before the
// daemon sleeps the least recently used one; 0 sets no limit.
func MaxActivePreviews(home string) (int, error) {
	if raw, ok := os.LookupEnv("ARBOVEIL_MAX_ACTIVE_PREVIEWS"); ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("ARBOVEIL_MAX_ACTIVE_PREVIEWS must be 0 or more")
		}
		return n, nil
	}
	var machine struct {
		MaxActivePreviews int `toml:"max_active_previews"`
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "config.toml"), &machine); err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if machine.MaxActivePreviews < 0 {
		return 0, fmt.Errorf("max_active_previews must be 0 or more")
	}
	return machine.MaxActivePreviews, nil
}

func DatabaseMode(mode string) string {
	if mode == "mysql-pool" || mode == "mysql-schema" {
		return "mysql"
	}
	return mode
}
