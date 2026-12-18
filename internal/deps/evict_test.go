package deps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
)

// Retention follows last use rather than creation order and never counts live pools as idle.
func TestPoolRetention(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	cfg := &config.Config{Deps: config.DepsConfig{Paths: []string{"node_modules"}, Lockfiles: []string{"package-lock.json"}, Strategy: "hash-pool"}}
	var names []string
	var active string
	defer func() { _, _ = Evict(home, nil, 0, nil, map[string]bool{}) }()
	for _, version := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		wt := t.TempDir()
		lock := `{"name":"sample","version":"` + version + `","lockfileVersion":3}`
		for _, p := range []string{root, wt} {
			mustWrite(t, filepath.Join(p, "package-lock.json"), lock)
		}
		mustWrite(t, filepath.Join(root, "node_modules", "sample", "index.js"), `module.exports='`+version+`'`)
		result, e := Provision(home, root, wt, cfg, false)
		if e != nil {
			t.Fatal(e)
		}
		names = append(names, filepath.Base(filepath.Dir(result.Paths[0].PoolPath)))
		if version == "1.2.0" {
			active = wt
		} else if _, e = CleanWorktree(wt, root, cfg); e != nil {
			t.Fatal(e)
		}
	}
	defer func() { _, _ = CleanWorktree(active, root, cfg) }()
	removed, e := Evict(home, []string{active}, 1, map[string]int64{names[0]: time.Now().Add(time.Second).UnixNano()}, map[string]bool{})
	if e != nil || len(removed) != 1 || removed[0] != names[1] {
		t.Fatalf("pool order %v, removed %v: %v", names, removed, e)
	}
	aged, e := evict(home, []string{active}, 0, nil, map[string]bool{}, time.Now().AddDate(0, 0, 31), nil, 5_000_000_000)
	if e != nil || len(aged) != 1 || aged[0] != names[0] {
		t.Fatalf("expected age pruning to leave only the pinned pool: %v %v", aged, e)
	}
	if e = os.Remove(filepath.Join(active, "node_modules", "sample", "index.js")); e == nil {
		t.Fatal("a package link allowed deletion from a shared pool")
	}
	if _, e = os.Stat(filepath.Join(active, "node_modules", "sample", "index.js")); e != nil {
		t.Fatal(e)
	}
}

// Recently used pools count toward the size budget, but only unused pools can be pruned.
func TestPoolSizePruning(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "deps")
	older := "app-" + strings.Repeat("a", 64)
	newer := "app-" + strings.Repeat("b", 64)
	pinned := "app-" + strings.Repeat("c", 64)
	content := "module.exports = 'preview fixture';"
	for _, name := range []string{older, newer, pinned} {
		mustWrite(t, filepath.Join(dir, name, "node_modules", "preview", "index.js"), content)
	}
	sizes, e := MeasurePools(home)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().Add(3 * time.Hour)
	access := map[string]int64{older: now.Add(-2 * time.Hour).UnixNano(), newer: now.Add(-time.Hour).UnixNano(), pinned: now.UnixNano()}
	removed, e := evict(home, nil, 0, access, map[string]bool{pinned: true}, now, sizes, int64(2*len(content)))
	if e != nil || len(removed) != 1 || removed[0] != older {
		t.Fatalf("expected size pruning to evict only the oldest unused pool: %v, %v", removed, e)
	}
}
