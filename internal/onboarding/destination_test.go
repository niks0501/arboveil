package onboarding

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func directoryAlias(t *testing.T, target string) string {
	t.Helper()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := deps.CreateJunction(alias, target); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := deps.UnlinkJunctionSafe(alias); err != nil {
			t.Error(err)
		}
	})
	return alias
}

// The Git hook compatibility fix must compare the physical checkout and common directory.
func TestGitHookThroughCheckoutAlias(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "team checkout")
	if out, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	alias := filepath.Join(directoryAlias(t, parent), "team checkout")
	result, err := Integrate(alias, []string{"git"})
	if err != nil || len(result.FilesWritten) != 1 || result.FilesWritten[0] != ".git/hooks/post-checkout" {
		t.Fatalf("wrong hook destination: %+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git/hooks/post-checkout")); err != nil {
		t.Fatal(err)
	}
}

// The startup approval contract excludes both checkout trees, even before a new home exists.
func TestStartupPrivateHomeAliases(t *testing.T) {
	main, linked, home := t.TempDir(), t.TempDir(), t.TempDir()
	wt := &gitwt.Info{MainRepoPath: gitwt.NormalizePath(main), WorktreePath: gitwt.NormalizePath(linked)}
	mustWrite(t, filepath.Join(linked, "arboveil.toml"), "version=2\nproject='shop'\n")
	for _, dir := range []string{main, linked} {
		alias := directoryAlias(t, dir)
		for _, unsafe := range []string{alias, filepath.Join(alias, "private", "runtime")} {
			_, err := ManageStartup(wt, unsafe, "install", "codex")
			if err == nil || aperr.From(err).Code != "INTEGRATION_CONFLICT" {
				t.Fatalf("checkout-local approval through %s: %v", unsafe, err)
			}
		}
		for _, name := range []string{"private", "startup", ".codex"} {
			if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
				t.Fatalf("refused setup touched %s: %v", name, err)
			}
		}
	}
	alias := directoryAlias(t, home)
	if _, err := ManageStartup(wt, alias, "install", "codex"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, home} {
		if cfg, _ := ApprovedStartup(wt, path, "codex"); cfg == nil {
			t.Fatalf("missing approval via %s", path)
		}
	}
	if cfg, _ := ApprovedStartup(wt, t.TempDir(), "codex"); cfg != nil {
		t.Fatal("a different runtime home inherited approval")
	}
	if _, err := ManageStartup(wt, home, "remove", "codex"); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(home, "startup")); err != nil || len(entries) != 0 {
		t.Fatalf("approval survived removal: %v %v", entries, err)
	}
}

// Preflight covers the linked Codex discovery directory as well as the main hook and approval.
func TestCodexDiscoveryDestinationConflict(t *testing.T) {
	main, linked, home := t.TempDir(), t.TempDir(), t.TempDir()
	wt := &gitwt.Info{MainRepoPath: main, WorktreePath: linked}
	mustWrite(t, filepath.Join(linked, "arboveil.toml"), "version=2\nproject='shop'\n")
	mustWrite(t, filepath.Join(linked, ".codex"), "team configuration\n")
	_, err := ManageStartup(wt, home, "install", "codex,gemini")
	if err == nil || aperr.From(err).Code != "INTEGRATION_CONFLICT" {
		t.Errorf("expected Codex preflight conflict: %v", err)
	}
	for _, path := range []string{filepath.Join(main, ".codex"), filepath.Join(home, "startup"), filepath.Join(linked, ".gemini")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("partial setup at %s: %v", path, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(linked, ".codex")); err != nil || string(b) != "team configuration\n" {
		t.Fatalf("changed discovery destination: %s %v", b, err)
	}
}

// Reproduce the installer parent-swap regression between preflight and apply without racing a writer.
func TestGuideDestinationRechecked(t *testing.T) {
	home := t.TempDir()
	root, err := openScope(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	c, err := readChange(root, sharedSkill)
	if err != nil {
		t.Fatal(err)
	}
	c.after = content
	target := filepath.Join(home, "other")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".agents")
	// A relative link stays inside os.Root, so confinement alone cannot prevent a stray directory.
	if runtime.GOOS == "windows" {
		err = deps.CreateJunction(link, target)
	} else {
		err = os.Symlink("other", link)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deps.UnlinkJunctionSafe(link); err != nil {
			t.Error(err)
		}
	}()
	if err := c.apply(root); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("expected refusal of replaced parent, got %v", err)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("created a directory before rechecking: %v %v", entries, err)
	}
}
