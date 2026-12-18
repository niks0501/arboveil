package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
