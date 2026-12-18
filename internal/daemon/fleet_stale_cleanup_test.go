package daemon

import (
	"bytes"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/gitwt"
	_ "modernc.org/sqlite"
)

// A delayed cleanup of lease A must not tear down lease B after the same path was hydrated on another branch.
func TestRemoveRefusesStaleLeaseAfterReplacement(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	mainRepo := filepath.Join(root, "main")
	wtPath := filepath.Join(root, "checkout")
	seedPath := filepath.Join(root, "golden-seed.sqlite")

	runGit(t, root, "init", "-b", "main", mainRepo)
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("seed checkout\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, mainRepo, "add", "README.md")
	runGit(t, mainRepo, "commit", "-m", "seed")
	runGit(t, mainRepo, "worktree", "add", "-b", "feat/a", wtPath)
	writeSeedDB(t, seedPath)
	seedBytes, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}

	port := freeLoopbackPort(t)
	d, err := Start(Options{HomeDir: filepath.Join(root, "home"), ProxyPort: port})
	if err != nil {
		t.Fatalf("daemon Start failed: %v", err)
	}
	defer d.Shutdown()

	cfg := &config.Config{Project: "stalecleanup", Database: config.DatabaseConfig{Mode: "sqlite-backup", GoldenPath: seedPath}}
	key := gitwt.NormalizePath(wtPath)

	// Lease A: hydrate the first branch through the production provisioning path.
	infoA, err := gitwt.Detect(wtPath)
	if err != nil {
		t.Fatalf("detect worktree A: %v", err)
	}
	if _, err := d.provision(ctx, infoA, cfg, "", false, nil); err != nil {
		t.Fatalf("hydrate A: %v", err)
	}
	leaseA := mustLease(t, d, key)
	if leaseA.Branch != "feat/a" || leaseA.DBPath == "" {
		t.Fatalf("lease A not captured with its database: %+v", leaseA)
	}

	// Lease B: switch the same checkout to a distinct branch and hydrate it at the same path.
	runGit(t, wtPath, "switch", "-c", "feat/b")
	infoB, err := gitwt.Detect(wtPath)
	if err != nil {
		t.Fatalf("detect worktree B: %v", err)
	}
	if _, err := d.provision(ctx, infoB, cfg, "", false, nil); err != nil {
		t.Fatalf("hydrate B: %v", err)
	}
	leaseB := mustLease(t, d, key)
	if leaseB.Branch != "feat/b" || leaseB.Slug == leaseA.Slug || leaseB.UpdatedAt == leaseA.UpdatedAt {
		t.Fatalf("lease B must differ from stale lease A before cleanup: A=%+v B=%+v", leaseA, leaseB)
	}
	if got := readSeedMarker(t, leaseB.DBPath); got != "golden-seed" {
		t.Fatalf("lease B clone unreadable before cleanup: marker %q", got)
	}

	// Cleanup with stale lease A must refuse before stopping, dropping or deleting anything.
	unlinked, err := d.remove(ctx, *leaseA, false)
	if err == nil || !strings.Contains(err.Error(), "lease changed during cleanup") {
		t.Fatalf("stale cleanup of A: want lease-changed refusal, got unlinked=%v err=%v", unlinked, err)
	}
	current := mustLease(t, d, key)
	if current.UpdatedAt != leaseB.UpdatedAt || current.Branch != "feat/b" {
		t.Fatalf("refused cleanup changed lease B: before=%+v after=%+v", leaseB, current)
	}
	if got := readSeedMarker(t, current.DBPath); got != "golden-seed" {
		t.Fatalf("refused cleanup damaged lease B's clone: marker %q", got)
	}

	// Current cleanup of B must still succeed and leave the golden seed untouched.
	if _, err := d.remove(ctx, *current, false); err != nil {
		t.Fatalf("current cleanup of B failed: %v", err)
	}
	if rec, err := d.store.GetWorktree(key); err != nil || rec != nil {
		t.Fatalf("current cleanup left lease record: rec=%+v err=%v", rec, err)
	}
	if _, err := os.Stat(current.DBPath); !os.IsNotExist(err) {
		t.Fatalf("current cleanup left B's clone behind: %v", err)
	}
	after, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatalf("golden seed missing after cleanup: %v", err)
	}
	if !bytes.Equal(seedBytes, after) {
		t.Fatal("golden seed bytes changed during hydrate or cleanup")
	}
	if got := readSeedMarker(t, seedPath); got != "golden-seed" {
		t.Fatalf("golden seed unreadable after cleanup: marker %q", got)
	}
}

func mustLease(t *testing.T, d *Daemon, key string) *state.WorktreeRecord {
	t.Helper()
	rec, err := d.store.GetWorktree(key)
	if err != nil {
		t.Fatalf("read lease: %v", err)
	}
	if rec == nil {
		t.Fatalf("no lease recorded at %s", key)
	}
	return rec
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=arboveil-test", "GIT_AUTHOR_EMAIL=test@arboveil.invalid",
		"GIT_COMMITTER_NAME=arboveil-test", "GIT_COMMITTER_EMAIL=test@arboveil.invalid",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func writeSeedDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE seed_marker (name TEXT NOT NULL); INSERT INTO seed_marker (name) VALUES ('golden-seed');`); err != nil {
		t.Fatalf("seed golden database: %v", err)
	}
}

func readSeedMarker(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(path)))
	if err != nil {
		return ""
	}
	defer db.Close()
	var name string
	if err := db.QueryRow(`SELECT name FROM seed_marker`).Scan(&name); err != nil {
		return ""
	}
	return name
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
