package daemon

import (
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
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
