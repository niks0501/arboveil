package deps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Source: SCR-626 Careful review area (NTFS hash-pool safety, never linking to main repo, RemoveDirectoryW unlink, mutable caches, lockfile drift).
func TestHashPoolSafetyAndNonTraversingClean(t *testing.T) {
	homeDir := t.TempDir()
	defer func() { _ = ClearReadOnlyTree(filepath.Join(homeDir, "deps")) }()

	mainDir := t.TempDir()
	wt1 := t.TempDir()
	wt2 := t.TempDir()

	lockV1 := `{"name":"demo","lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"1.0.0"}}}`
	lockV2 := `{"name":"demo","lockfileVersion":3,"packages":{"node_modules/pkg":{"version":"2.0.0"}}}`

	// Populate main repo with lockfile + node_modules + mutable .vite cache (which must NOT enter immutable pool).
	mustWrite(t, filepath.Join(mainDir, "package-lock.json"), lockV1)
	mustWrite(t, filepath.Join(mainDir, "node_modules", "pkg", "index.js"), "module.exports = 'v1';\n")
	mustWrite(t, filepath.Join(mainDir, "node_modules", ".vite", "stale.json"), `{"stale":true}`)
	mustWrite(t, filepath.Join(mainDir, "artisan"), "#!/usr/bin/env php\n")

	// Worktree 1 shares identical lockfile; worktree 2 has drifted lockfile.
	mustWrite(t, filepath.Join(wt1, "package-lock.json"), lockV1)
	mustWrite(t, filepath.Join(wt1, "artisan"), "#!/usr/bin/env php\n")
	mustWrite(t, filepath.Join(wt2, "package-lock.json"), lockV2)

	cfg := &config.Config{
		Version: 2,
		Project: "demo",
		Deps: config.DepsConfig{
			Strategy:  "hash-pool",
			Paths:     []string{"node_modules"},
			Lockfiles: []string{"package-lock.json"},
			InstallCmd: map[string]string{
				"node_modules": `node -e "const fs=require('fs');fs.mkdirSync('node_modules/pkg',{recursive:true});fs.writeFileSync('node_modules/pkg/index.js','module.exports = \"v2\";\n')"`,
			},
		},
	}

	res1, err := Provision(homeDir, mainDir, wt1, cfg, false)
	if err != nil {
		t.Fatalf("Provision wt1 failed: %v", err)
	}
	if len(res1.Paths) != 1 || res1.Paths[0].Tier != "hash-pool" {
		t.Fatalf("expected hash-pool tier for wt1, got %+v", res1.Paths)
	}
	poolPath := res1.Paths[0].PoolPath
	if !strings.HasPrefix(strings.ToLower(gitwt.NormalizePath(poolPath)), strings.ToLower(gitwt.NormalizePath(filepath.Join(homeDir, "deps")))) {
		t.Fatalf("pool path %q is not inside homeDir/deps", poolPath)
	}

	// For node_modules, wt1/node_modules is a real per-worktree directory whose package entries
	// link into the immutable hash pool (NEVER main repo), keeping node_modules/.vite writable locally.
	wt1NM := filepath.Join(wt1, "node_modules")
	if isRootJ, err := IsJunction(wt1NM); err != nil || isRootJ {
		t.Fatalf("expected wt1/node_modules to be a real per-worktree directory, isRootJ=%v err=%v", isRootJ, err)
	}
	wt1Pkg := filepath.Join(wt1NM, "pkg")
	isJ, err := IsJunction(wt1Pkg)
	if err != nil || !isJ {
		t.Fatalf("expected wt1/node_modules/pkg to be a junction/symlink, isJ=%v err=%v", isJ, err)
	}
	target, err := ReadJunctionTarget(wt1Pkg)
	if err != nil {
		t.Fatalf("ReadJunctionTarget failed: %v", err)
	}
	if !gitwt.PathEqual(target, filepath.Join(poolPath, "pkg")) {
		t.Fatalf("junction target %q != poolPath/pkg %q", target, filepath.Join(poolPath, "pkg"))
	}
	if gitwt.PathEqual(target, filepath.Join(mainDir, "node_modules", "pkg")) {
		t.Fatalf("SAFETY VIOLATION: junction points directly at main repo node_modules!")
	}

	// Verify mutable .vite cache was NOT copied into immutable hash pool, and IS writable per worktree!
	if _, err := os.Stat(filepath.Join(poolPath, ".vite")); !os.IsNotExist(err) {
		t.Fatalf("expected .vite cache excluded from immutable hash pool")
	}
	if err := os.WriteFile(filepath.Join(wt1NM, ".vite", "deps.json"), []byte(`{"wt":"wt1"}`), 0o644); err != nil {
		t.Fatalf("expected per-worktree node_modules/.vite to be writable, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(poolPath, ".vite", "deps.json")); !os.IsNotExist(err) {
		t.Fatalf("SAFETY VIOLATION: wt1 .vite write leaked into shared pool!")
	}

	// Verify hash pool enforces read-only on BOTH existing files AND directory creation (Windows deny-write ACL / POSIX 0555).
	poolFile := filepath.Join(poolPath, "pkg", "index.js")
	if f, werr := os.OpenFile(poolFile, os.O_WRONLY|os.O_APPEND, 0); werr == nil {
		_ = f.Close()
		t.Fatalf("SAFETY VIOLATION: expected hash pool file %s to reject writes", poolFile)
	}
	if werr := os.WriteFile(filepath.Join(poolPath, "injected.txt"), []byte("leak"), 0o644); werr == nil {
		t.Fatalf("SAFETY VIOLATION: expected hash pool root directory %s to reject new file creation", poolPath)
	}
	if werr := os.WriteFile(filepath.Join(wt1Pkg, "injected.txt"), []byte("leak"), 0o644); werr == nil {
		t.Fatalf("SAFETY VIOLATION: expected write through package junction %s into shared pool to fail loudly", wt1Pkg)
	}

	// Verify per-worktree mutable caches were created in wt1.
	for _, rel := range []string{"node_modules/.vite", "node_modules/.cache", "bootstrap/cache", "storage/logs"} {
		if fi, serr := os.Stat(filepath.Join(wt1, filepath.FromSlash(rel))); serr != nil || !fi.IsDir() {
			t.Fatalf("expected isolated mutable cache dir %s in wt1", rel)
		}
	}

	// Verify lockfile drift in wt2 does NOT link to wt1's v1 hash pool and runs isolated install instead.
	res2, err := Provision(homeDir, mainDir, wt2, cfg, false)
	if err != nil {
		t.Fatalf("Provision wt2 failed: %v", err)
	}
	if !res2.Paths[0].Drifted {
		t.Fatalf("expected lockfile drift detected for wt2, got %+v", res2.Paths[0])
	}
	if res2.Paths[0].Tier != "install" {
		t.Fatalf("drifted worktree must isolate via install instead of linking mismatched hash pool: %+v", res2.Paths[0])
	}
	if b, err := os.ReadFile(filepath.Join(wt2, "node_modules", "pkg", "index.js")); err != nil || !strings.Contains(string(b), "v2") {
		t.Fatalf("expected isolated v2 install in wt2, got err=%v content=%q", err, string(b))
	}

	// Verify CleanWorktree unlinks wt1 junction safely WITHOUT modifying pool or main repo files!
	unlinked, err := CleanWorktree(wt1, mainDir, cfg)
	if err != nil {
		t.Fatalf("CleanWorktree failed: %v", err)
	}
	if len(unlinked) != 1 || unlinked[0] != "node_modules" {
		t.Fatalf("expected node_modules unlinked, got %+v", unlinked)
	}
	if _, err := os.Lstat(wt1NM); !os.IsNotExist(err) {
		t.Fatalf("expected wt1/node_modules removed after clean")
	}
	// Hash pool file and main repo file must remain byte-identical!
	if b, err := os.ReadFile(poolFile); err != nil || string(b) != "module.exports = 'v1';\n" {
		t.Fatalf("CRITICAL: CleanWorktree damaged hash pool file! err=%v content=%q", err, string(b))
	}
	if b, err := os.ReadFile(filepath.Join(mainDir, "node_modules", "pkg", "index.js")); err != nil || string(b) != "module.exports = 'v1';\n" {
		t.Fatalf("CRITICAL: CleanWorktree damaged main repo file! err=%v content=%q", err, string(b))
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Source: ARBO-4 F4 (nested Windows junctions/symlinks inside node_modules such as npm workspaces are materialized cleanly inside the pool without pointing back to main repo).
func TestHashPoolMaterializesNestedWorkspaceJunction(t *testing.T) {
	homeDir := t.TempDir()
	defer func() { _ = ClearReadOnlyTree(filepath.Join(homeDir, "deps")) }()

	mainDir := t.TempDir()
	wt1 := t.TempDir()

	lock := `{"name":"ws-demo","lockfileVersion":3}`
	mustWrite(t, filepath.Join(mainDir, "package-lock.json"), lock)
	mustWrite(t, filepath.Join(wt1, "package-lock.json"), lock)
	mustWrite(t, filepath.Join(mainDir, "packages", "ui", "index.js"), "module.exports = 'ui';\n")
	if err := os.MkdirAll(filepath.Join(mainDir, "node_modules", "@ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Create a nested workspace junction/symlink inside mainDir/node_modules/@ws/ui -> mainDir/packages/ui.
	wsLink := filepath.Join(mainDir, "node_modules", "@ws", "ui")
	if err := CreateJunction(wsLink, filepath.Join(mainDir, "packages", "ui")); err != nil {
		t.Fatalf("failed to create nested workspace junction: %v", err)
	}
	defer func() { _ = UnlinkJunctionSafe(wsLink) }()

	cfg := &config.Config{
		Version: 2,
		Project: "ws-demo",
		Deps: config.DepsConfig{
			Strategy:  "hash-pool",
			Paths:     []string{"node_modules"},
			Lockfiles: []string{"package-lock.json"},
		},
	}

	res, err := Provision(homeDir, mainDir, wt1, cfg, false)
	if err != nil {
		t.Fatalf("Provision with nested workspace junction failed: %v", err)
	}
	poolUI := filepath.Join(res.Paths[0].PoolPath, "@ws", "ui")
	if isJ, _ := IsJunction(poolUI); isJ {
		t.Fatalf("nested workspace link in pool must be materialized, not left pointing back at main repo")
	}
	b, err := os.ReadFile(filepath.Join(poolUI, "index.js"))
	if err != nil || string(b) != "module.exports = 'ui';\n" {
		t.Fatalf("expected materialized workspace file in pool, err=%v content=%q", err, string(b))
	}
	_, _ = CleanWorktree(wt1, mainDir, cfg)
}
