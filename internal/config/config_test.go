package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
)

// Verifies arboveil.toml v2 schema validation, topological service startup ordering, and cycle detection.
func TestConfigLoadAndServiceOrder(t *testing.T) {
	dir := t.TempDir()
	raw := `version = 2
project = "My App"

[env]
files = [".env"]
default_policy = "copy-safe"

[services.api]
cmd = "php artisan serve --port=${PORT}"
depends_on = ["dbproxy"]

[services.vite]
cmd = "npm run dev -- --port ${PORT}"
depends_on = ["api"]
hmr = true

[services.dbproxy]
cmd = "node proxy.js"
`
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, _, err := Load(dir, dir, "")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Project != "my-app" {
		t.Fatalf("expected slugified project my-app, got %q", cfg.Project)
	}
	order, err := cfg.ServiceOrder()
	if err != nil {
		t.Fatalf("ServiceOrder failed: %v", err)
	}
	got := strings.Join(order, ",")
	if got != "dbproxy,api,vite" {
		t.Fatalf("expected topological order dbproxy,api,vite, got %q", got)
	}

	// Verify cyclic dependency returns CONFIG_SERVICE_CYCLE.
	cfg.Services["dbproxy"] = ServiceConfig{Cmd: "node proxy.js", DependsOn: []string{"vite"}}
	if _, err := cfg.ServiceOrder(); err == nil || !strings.Contains(err.Error(), "CONFIG_SERVICE_CYCLE") {
		t.Fatalf("expected CONFIG_SERVICE_CYCLE error, got %v", err)
	}
}

// ARBO-161 part 6: hmr_paths is read per service, and an entry that would take
// every request or never match is refused.
func TestHMRPaths(t *testing.T) {
	load := func(paths string) (*Config, error) {
		dir := t.TempDir()
		body := "version = 2\n[services.web]\ncmd = \"npm run dev\"\nhmr_paths = " + paths + "\n"
		if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(dir, dir, "")
		return cfg, err
	}
	cfg, err := load(`["/docs/_next/webpack-hmr", "/live/"]`)
	if err != nil || strings.Join(cfg.Services["web"].HMRPaths, " ") != "/docs/_next/webpack-hmr /live/" {
		t.Fatalf("%+v %v", cfg, err)
	}
	for _, bad := range []string{`["/"]`, `["live"]`, `[""]`, `["/ws?token=1"]`} {
		if _, err := load(bad); err == nil || aperr.From(err).Code != "CONFIG_INVALID_HMR_PATH" {
			t.Errorf("hmr_paths = %s: %v", bad, err)
		}
	}
}

// Intent (database settings): template_source is auto, migrate or base, env_key is never the shadow
// address, and schema_paths stay in the worktree.
func TestDatabaseTemplateSettingsValidation(t *testing.T) {
	for _, c := range []struct {
		database DatabaseConfig
		code     string
	}{
		{DatabaseConfig{Mode: "none", TemplateSource: "copy"}, "CONFIG_INVALID_TEMPLATE_SOURCE"},
		{DatabaseConfig{Mode: "pg-template", EnvKey: "shadow_database_url"}, "CONFIG_INVALID_ENV_KEY"},
		{DatabaseConfig{Mode: "none", SchemaPaths: []string{"../shared"}}, "CONFIG_INVALID_SCHEMA_PATH"},
		{DatabaseConfig{Mode: "none", TemplateSource: "base", SchemaPaths: []string{"sql/schema"}}, ""},
	} {
		cfg := &Config{Database: c.database}
		cfg.ApplyDefaults("shop")
		err := cfg.Validate()
		var coded *aperr.Error
		if c.code == "" && err != nil || c.code != "" && (!errors.As(err, &coded) || coded.Code != c.code) {
			t.Errorf("%+v: %v, want %q", c.database, err, c.code)
		}
	}
}
