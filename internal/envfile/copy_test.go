package envfile

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

func copyWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// linkDir makes link a directory link, a junction where symlinks need privilege.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}
}

func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

// Intent: the guarded copy_files ask - only gitignored files matching the
// patterns reach a worktree, links never carry a read or write outside the
// checkouts, a file the worktree has is kept, and block_live_keys holds for .env files.
func TestCopyFilesGuards(t *testing.T) {
	main, worktree, outside := t.TempDir(), t.TempDir(), t.TempDir()
	copyGit(t, main, "init", "-b", "main")
	copyWrite(t, filepath.Join(main, ".gitignore"), "*.local\n*.pem\n.env*\nshared\nnode_modules/\n")
	copyWrite(t, filepath.Join(main, "tracked.local"), "tracked\n")
	copyGit(t, main, "add", "-f", ".gitignore", "tracked.local")

	const live = "sk_live_copy_files_secret_4242"
	copyWrite(t, filepath.Join(main, "certs", "dev.pem"), "certificate\n")
	copyWrite(t, filepath.Join(main, ".env.test"), "STRIPE_KEY="+live+"\nAPP_NAME=shop # "+live+"\nSTRIPE_KEY="+live+"\n# STRIPE_KEY="+live+"\n")
	copyWrite(t, filepath.Join(main, ".env"), "APP_NAME=shop\n")
	copyWrite(t, filepath.Join(main, "settings.local"), "main value\n")
	copyWrite(t, filepath.Join(main, "notes.txt"), "untracked but not ignored\n")
	copyWrite(t, filepath.Join(main, "node_modules", "pkg", "cache.local"), "dependency\n")
	copyWrite(t, filepath.Join(main, "keys", "id.pem"), "destination folder is a link\n")

	copyWrite(t, filepath.Join(outside, "stolen.local"), "outside\n")
	linkDir(t, outside, filepath.Join(main, "shared"))
	copyWrite(t, filepath.Join(outside, "hard-source"), "outside\n")
	if err := os.Link(filepath.Join(outside, "hard-source"), filepath.Join(main, "hard.local")); err != nil {
		t.Fatal(err)
	}

	escape := t.TempDir()
	linkDir(t, escape, filepath.Join(worktree, "keys"))
	copyWrite(t, filepath.Join(worktree, "settings.local"), "worktree value\n")

	cfg := &config.Config{
		Env: config.EnvConfig{
			Files:         []string{".env"},
			DefaultPolicy: "copy-safe",
			CopyFiles:     []string{"*.local", "*.pem", ".env*", "notes.txt", "shared/"},
		},
		Guard: config.GuardConfig{BlockLiveKeys: true},
	}
	copied, err := CopyFiles(context.Background(), main, worktree, cfg, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, c := range copied {
		names = append(names, c.Path)
	}
	if want := []string{".env.test", "certs/dev.pem"}; !slices.Equal(names, want) {
		t.Fatalf("copied = %v, want %v", names, want)
	}
	env, err := os.ReadFile(filepath.Join(worktree, ".env.test"))
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != "STRIPE_KEY=\nAPP_NAME=shop # \nSTRIPE_KEY=\n# STRIPE_KEY=\n" {
		t.Fatalf("live key survived or the file changed otherwise:\n%s", strings.ReplaceAll(string(env), live, "<live>"))
	}
	blocked := copied[0].BlockedLiveKeys
	if len(blocked) != 1 || blocked[0].Key != "STRIPE_KEY" || strings.Contains(blocked[0].Masked, live) {
		t.Fatalf("expected one masked STRIPE_KEY finding, got %d", len(blocked))
	}
	if got, _ := os.ReadFile(filepath.Join(worktree, "settings.local")); string(got) != "worktree value\n" {
		t.Fatalf("existing worktree file was overwritten: %q", got)
	}
	if escaped := filesUnder(t, escape); len(escaped) != 0 {
		t.Fatalf("wrote through a destination link: %v", escaped)
	}
}
