package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Intent: f-detach-untested - handleHydrate with Detach=true completes provisioning and records the
// worktree lease even when the HTTP client context is already cancelled.
func TestHandleHydrateDetachSurvivesClientCancel(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	d, err := Start(Options{HomeDir: home, ProxyPort: freeLoopbackPort(t)})
	if err != nil {
		t.Fatalf("daemon Start: %v", err)
	}
	defer d.Shutdown()

	wt := &gitwt.Info{
		WorktreePath: gitwt.NormalizePath(repo),
		MainRepoPath: gitwt.NormalizePath(repo),
		GitCommonDir: filepath.Join(gitwt.NormalizePath(repo), ".git"),
		Branch:       "main",
		Slug:         "main-detach",
		IsMain:       true,
	}
	cfg := &config.Config{
		Version:  2,
		Project:  "detachproj",
		Deps:     config.DepsConfig{Strategy: "none"},
		Database: config.DatabaseConfig{Mode: "none"},
		Env:      config.EnvConfig{DefaultPolicy: "copy-safe"},
	}

	reqBody, err := json.Marshal(hydrateRequest{
		Worktree:       wt,
		Config:         cfg,
		Path:           filepath.Join(repo, "arboveil.toml"),
		HydrateOptions: HydrateOptions{Detach: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Simulate client disconnect before provisioning finishes.

	req := httptest.NewRequest(http.MethodPost, "/hydrate", bytes.NewReader(reqBody)).WithContext(ctx)
	rec := httptest.NewRecorder()
	d.handleHydrate(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected detached handleHydrate to succeed despite cancelled client context, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	s := d.session(wt.WorktreePath)
	if s.cached == nil {
		t.Fatalf("expected session cache to be populated after detached provision")
	}
}
