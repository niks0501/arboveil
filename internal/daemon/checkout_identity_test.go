package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/fileinput"
)

// Task intent: --no-hydrate does not reuse a hydration for a checkout replaced
// since it was set up, though its .git keeps the size and time.
func TestCompletionRefusesAReplacedCheckout(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("replaced")
	inputs := &fileinput.Snapshot{}
	h, err := d.provisionTracked(t.Context(), wt, &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}}, "", false, nil, inputs)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := d.complete(h, inputs)
	if err != nil {
		t.Fatal(err)
	}
	if !kept.current(wt) {
		t.Fatal("the checkout as hydrated was refused")
	}
	replace := func() {
		t.Helper()
		git := filepath.Join(wt.WorktreePath, ".git")
		info, err := os.Stat(git)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(git)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(git+".copy", b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(git+".copy", info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(git+".copy", git); err != nil {
			t.Fatal(err)
		}
	}
	replace()
	if kept.current(wt) {
		t.Fatal("a replaced checkout was reused")
	}
	// Replaced as its setup ended, as a post_hydrate hook could.
	if h, err = d.provisionTracked(t.Context(), wt, h.Config, "", false, nil, inputs); err != nil {
		t.Fatal(err)
	}
	replace()
	if kept, err = d.complete(h, inputs); err != nil {
		t.Fatal(err)
	}
	if kept.current(wt) {
		t.Fatal("a checkout replaced during setup was taken for the one set up")
	}
}
