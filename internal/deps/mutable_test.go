package deps

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

// Intent: the parallel-agent pain of `prisma generate` failing against a pooled
// node_modules - generated client folders, and any entry the repository names,
// are writable per worktree while other packages stay linked to the pool.
func TestPooledNodeModulesKeepsGeneratedEntriesWritable(t *testing.T) {
	home, main, wt := t.TempDir(), t.TempDir(), t.TempDir()
	defer func() { _ = ClearReadOnlyTree(filepath.Join(home, "deps")) }()

	const lock = `{"name":"demo","lockfileVersion":3}`
	mustWrite(t, filepath.Join(main, "package-lock.json"), lock)
	mustWrite(t, filepath.Join(wt, "package-lock.json"), lock)
	written := []string{".prisma/client/index.d.ts", "@prisma/client/index.js", "@acme/schema/types.js", "codegen/out.js"}
	linked := []string{"@prisma/engines", "@acme/util", "left-pad"}
	for _, rel := range written {
		mustWrite(t, filepath.Join(main, "node_modules", filepath.FromSlash(rel)), "from main\n")
	}
	for _, rel := range linked {
		mustWrite(t, filepath.Join(main, "node_modules", filepath.FromSlash(rel), "index.js"), "from main\n")
	}
	cfg := &config.Config{Version: 2, Project: "demo", Deps: config.DepsConfig{
		Strategy:       "hash-pool",
		Paths:          []string{"node_modules"},
		Lockfiles:      []string{"package-lock.json"},
		MutableEntries: []string{"@acme/schema", "codegen"},
	}}

	res, err := Provision(home, main, wt, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	pool := res.Paths[0].PoolPath
	for _, rel := range written {
		if err := os.WriteFile(filepath.Join(wt, "node_modules", filepath.FromSlash(rel)), []byte("generated here\n"), 0o644); err != nil {
			t.Fatalf("%s is not writable in the worktree: %v", rel, err)
		}
		if b, err := os.ReadFile(filepath.Join(pool, filepath.FromSlash(rel))); err != nil || string(b) != "from main\n" {
			t.Fatalf("write to %s reached the shared pool: %q %v", rel, b, err)
		}
	}
	for _, rel := range linked {
		if link, err := IsJunction(filepath.Join(wt, "node_modules", filepath.FromSlash(rel))); err != nil || !link {
			t.Fatalf("expected %s to stay linked to the pool, link=%v err=%v", rel, link, err)
		}
	}

	if _, err := CleanWorktree(wt, main, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(wt, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("node_modules left behind after clean: %v", err)
	}
	for _, rel := range linked {
		if b, err := os.ReadFile(filepath.Join(pool, filepath.FromSlash(rel), "index.js")); err != nil || string(b) != "from main\n" {
			t.Fatalf("clean damaged pooled %s: %q %v", rel, b, err)
		}
	}
}

// stubUV puts a uv on PATH whose offline cache is cold and which records, in the
// directory it runs from, every online sync.
func stubUV(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		mustWrite(t, filepath.Join(dir, "uv.cmd"), "@echo off\r\nif \"%2\"==\"--offline\" (\r\n  echo package not found in the cache 1>&2\r\n  exit /b 1\r\n)\r\nif not exist .venv mkdir .venv\r\necho synced>>.venv\\log\r\n")
	} else {
		mustWrite(t, filepath.Join(dir, "uv"), "#!/bin/sh\n[ \"$2\" = \"--offline\" ] && { echo 'package not found in the cache' >&2; exit 1; }\nmkdir -p .venv && echo synced >> .venv/log\n")
		if err := os.Chmod(filepath.Join(dir, "uv"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Intent: the parallel-agent pain of a shared virtualenv running another
// checkout's code - .venv is built by uv in its own project folder, never
// cloned or pooled, and a cold offline cache says how to fill it.
func TestVirtualenvIsInstalledNeverShared(t *testing.T) {
	stubUV(t)
	home, main, wt := t.TempDir(), t.TempDir(), t.TempDir()
	defer func() { _ = ClearReadOnlyTree(filepath.Join(home, "deps")) }()
	for _, root := range []string{main, wt} {
		mustWrite(t, filepath.Join(root, "api", "uv.lock"), "version = 1\n")
	}
	mustWrite(t, filepath.Join(main, "api", ".venv", "pyvenv.cfg"), "home = /usr/bin\n")
	cfg := &config.Config{Version: 2, Project: "demo", Deps: config.DepsConfig{
		Strategy:  "auto",
		Paths:     []string{"api/.venv"},
		Lockfiles: []string{"api/uv.lock"},
	}}

	var res *ProvisionResult
	for range 2 {
		var err error
		if res, err = Provision(home, main, wt, cfg, false); err != nil {
			t.Fatal(err)
		}
	}
	got := res.Paths[0]
	if got.Tier != "install" || got.PoolPath != "" {
		t.Fatalf("expected an install, got %+v", got)
	}
	if _, err := os.Stat(filepath.Join(wt, "api", ".venv", "pyvenv.cfg")); !os.IsNotExist(err) {
		t.Fatalf("the main checkout's virtualenv reached the worktree: %v", err)
	}
	log, err := os.ReadFile(filepath.Join(wt, "api", ".venv", "log"))
	if err != nil || strings.Count(string(log), "synced") != 1 {
		t.Fatalf("expected one sync in api/, got %q %v", log, err)
	}
	if len(got.Diagnostics) != 1 || !strings.Contains(got.Diagnostics[0].Hint, "run `uv sync` once in the main checkout") {
		t.Fatalf("expected a cold-cache hint, got %+v", got.Diagnostics)
	}
}
