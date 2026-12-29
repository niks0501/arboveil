package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// A delayed cleanup must not turn changed ownership into a generic tooling failure.
func TestStaleCleanupRefusal(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}}
	before, err := d.register(t.Context(), wt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.WorktreePath, "switch", "-c", "billing")
	replacement, err := gitwt.Detect(wt.WorktreePath)
	if err != nil {
		t.Fatal(err)
	}
	after, err := d.register(t.Context(), replacement, cfg)
	if err != nil || after.UpdatedAt == before.UpdatedAt {
		t.Fatalf("replacement lease: %+v, %v", after, err)
	}
	_, err = d.remove(t.Context(), *before, false)
	if a := aperr.From(err); a == nil || a.Code != "LEASE_CHANGED" {
		t.Fatalf("want LEASE_CHANGED for delayed cleanup, got %v", err)
	}
}

func TestDropAndMailRefusalCodes(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("billing")
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup"}}
	rec, err := d.register(t.Context(), wt, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Resolve the matching database name so restoreLease passes and drop hits
	// the DBPath mismatch check directly instead of restoreLease.
	name, _, _ := db.ResolveTarget(db.Options{
		Config:       config.DatabaseConfig{Mode: "sqlite-backup"},
		Project:      rec.Project,
		Slug:         rec.Slug,
		MainRepoRoot: rec.MainRepoPath,
		WorktreeRoot: rec.WorktreePath,
	})
	rec.DBName = name
	rec.DBMode = "sqlite-backup"
	rec.DBPath = filepath.Join(wt.WorktreePath, "other.sqlite")
	if _, err := d.drop(t.Context(), *rec); aperr.From(err).Code != "LEASE_CHANGED" {
		t.Fatalf("want LEASE_CHANGED from mismatched drop DBPath, got %v", err)
	}

	mainEnv := filepath.Join(wt.MainRepoPath, ".env")
	if err := os.WriteFile(mainEnv, []byte("SMTP_PORT=1025\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wtEnv := filepath.Join(wt.WorktreePath, ".env")
	if err := os.Link(mainEnv, wtEnv); err != nil {
		t.Fatal(err)
	}
	if err := envfile.RepointMailFile(wt.MainRepoPath, wt.WorktreePath, ".env", 1025, 1026); aperr.From(err).Code != "ENV_ISOLATE_FAILED" {
		t.Fatalf("want ENV_ISOLATE_FAILED from linked main env repoint, got %v", err)
	}
}
