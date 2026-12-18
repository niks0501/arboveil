//go:build !windows

package deps

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

// Verifies copyDirRecursive preserves in-tree relative .bin symlinks (both node_modules/.bin and vendor/bin),
// skips dangling links safely under POSIX SetReadOnlyTree, and materializes out-of-tree workspace links.
func TestPOSIXPreservesInTreeBinSymlinksAndSkipsDangling(t *testing.T) {
	homeDir := t.TempDir()
	defer func() { _ = ClearReadOnlyTree(filepath.Join(homeDir, "deps")) }()

	mainDir := t.TempDir()
	wt1 := t.TempDir()

	pkgLock := `{"name":"posix-links","lockfileVersion":3}`
	compLock := `{"content-hash":"posix-comp-v1"}`
	mustWrite(t, filepath.Join(mainDir, "package-lock.json"), pkgLock)
	mustWrite(t, filepath.Join(wt1, "package-lock.json"), pkgLock)
	mustWrite(t, filepath.Join(mainDir, "composer.lock"), compLock)
	mustWrite(t, filepath.Join(wt1, "composer.lock"), compLock)

	// In-tree npm .bin relative symlink + dangling .bin symlink + out-of-tree workspace symlink.
	mustWrite(t, filepath.Join(mainDir, "node_modules", "vite", "bin", "vite.js"), "#!/usr/bin/env node\n")
	if err := os.MkdirAll(filepath.Join(mainDir, "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../vite/bin/vite.js", filepath.Join(mainDir, "node_modules", ".bin", "vite")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../missing/cli.js", filepath.Join(mainDir, "node_modules", ".bin", "broken")); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(mainDir, "packages", "ui", "index.js"), "module.exports = 1;\n")
	// Relative link inside the out-of-tree workspace pointing back into node_modules; must be materialized
	// rather than recreated at the shallower pool depth where ../../node_modules/... would dangle.
	if err := os.Symlink("../../node_modules/vite/bin/vite.js", filepath.Join(mainDir, "packages", "ui", "back-to-vite")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../packages/ui", filepath.Join(mainDir, "node_modules", "ui-ws")); err != nil {
		t.Fatal(err)
	}

	// Composer vendor/bin relative symlink pointing to ../acme/tool/bin/tool.
	mustWrite(t, filepath.Join(mainDir, "vendor", "autoload.php"), "<?php\n")
	mustWrite(t, filepath.Join(mainDir, "vendor", "acme", "tool", "bin", "run.sh"), "#!/bin/sh\n")
	if err := os.MkdirAll(filepath.Join(mainDir, "vendor", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../acme/tool/bin/run.sh", filepath.Join(mainDir, "vendor", "bin", "run.sh")); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Version: 2,
		Project: "posix-links",
		Deps: config.DepsConfig{
			Strategy:  "hash-pool",
			Paths:     []string{"node_modules", "vendor"},
			Lockfiles: []string{"package-lock.json", "composer.lock"},
		},
	}

	res, err := Provision(homeDir, mainDir, wt1, cfg, false)
	if err != nil {
		t.Fatalf("Provision failed: %v", err)
	}

	// 1. node_modules/.bin/vite must remain a relative symlink with the original target.
	poolBinVite := filepath.Join(res.Paths[0].PoolPath, ".bin", "vite")
	target, err := os.Readlink(poolBinVite)
	if err != nil {
		t.Fatalf("expected %s to remain a symlink: %v", poolBinVite, err)
	}
	if target != "../vite/bin/vite.js" {
		t.Fatalf("expected symlink target ../vite/bin/vite.js, got %q", target)
	}

	// 2. Dangling symlink must have been skipped (not copied into pool).
	if _, err := os.Lstat(filepath.Join(res.Paths[0].PoolPath, ".bin", "broken")); !os.IsNotExist(err) {
		t.Fatalf("expected dangling symlink .bin/broken to be skipped")
	}

	// 3. Out-of-tree workspace symlink and its nested relative link back into node_modules must be materialized.
	poolWS := filepath.Join(res.Paths[0].PoolPath, "ui-ws")
	if fi, err := os.Lstat(poolWS); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected out-of-tree workspace link materialized as real dir, err=%v", err)
	}
	poolBackLink := filepath.Join(poolWS, "back-to-vite")
	if fi, err := os.Lstat(poolBackLink); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected relative link inside materialized workspace dir to be copied as a regular file, err=%v", err)
	}

	// 4. Composer vendor/bin/run.sh in wt1 must stay a relative symlink resolving through vendor/acme junction.
	wtVendorBin := filepath.Join(wt1, "vendor", "bin", "run.sh")
	vTarget, err := os.Readlink(wtVendorBin)
	if err != nil || vTarget != "../acme/tool/bin/run.sh" {
		t.Fatalf("expected vendor/bin/run.sh symlink target ../acme/tool/bin/run.sh, got %q (err=%v)", vTarget, err)
	}

	_, _ = CleanWorktree(wt1, mainDir, cfg)
}
