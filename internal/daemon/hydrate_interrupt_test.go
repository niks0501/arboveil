package daemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func hydrationWorktrees(t *testing.T) (*Daemon, func(string) *gitwt.Info) {
	t.Helper()
	root := t.TempDir()
	main := filepath.Join(root, "main")
	runGit(t, root, "init", "-b", "main", main)
	runGit(t, main, "commit", "--allow-empty", "-m", "initial")
	d, err := Start(Options{HomeDir: filepath.Join(root, "home"), ProxyPort: freeLoopbackPort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	return d, func(branch string) *gitwt.Info {
		t.Helper()
		path := filepath.Join(root, branch)
		runGit(t, main, "worktree", "add", "-b", branch, path)
		wt, err := gitwt.Detect(path)
		if err != nil {
			t.Fatal(err)
		}
		return wt
	}
}

func interruptHydrate(t *testing.T, d *Daemon, wt *gitwt.Info, cfg *config.Config) *db.Result {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	provision := d.provisionDB
	defer func() { d.provisionDB = provision }()
	var created *db.Result
	d.provisionDB = func(ctx context.Context, o db.Options, reset bool) (*db.Result, error) {
		before := mustLease(t, d, wt.WorktreePath)
		res, err := provision(ctx, o, reset)
		if err != nil {
			return nil, err
		}
		created = res
		cancel()
		if before.DBName != res.DBName || before.DBPath != res.DBPath || before.DBMode != res.Mode {
			t.Errorf("before creation lease named %q at %q (%s), created %q at %q (%s)", before.DBName, before.DBPath, before.DBMode, res.DBName, res.DBPath, res.Mode)
		}
		// SQLite finishes the copy successfully despite the disconnect. MySQL
		// loses the result entirely, so no final write or refill can run.
		if res.Mode == "sqlite-backup" {
			return res, nil
		}
		return nil, ctx.Err()
	}
	_, err := d.provision(ctx, wt, cfg, "", false, nil)
	if created == nil || (cfg.Database.Mode == "mysql" && !errors.Is(err, context.Canceled)) || (cfg.Database.Mode == "sqlite-backup" && err != nil) {
		t.Fatalf("expected cancellation after creation: %v", err)
	}
	lease := mustLease(t, d, wt.WorktreePath)
	if lease.DBName != created.DBName || lease.DBPath != created.DBPath {
		t.Errorf("interrupted lease names %q at %q, want %q at %q", lease.DBName, lease.DBPath, created.DBName, created.DBPath)
	}
	t.Logf("%s: created %s, interrupted lease %q at %q", wt.Branch, created.DBName, lease.DBName, lease.DBPath)
	return created
}

// Interrupted setup must leave the SQLite copy reusable and removable by clean.
func TestInterruptedSQLiteHydrate(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	a := checkout("checkout")
	seed := filepath.Join(a.MainRepoPath, "seed.sqlite")
	writeSeedDB(t, seed)
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup", GoldenPath: seed}}
	copyDB := interruptHydrate(t, d, a, cfg)
	if lease := mustLease(t, d, a.WorktreePath); lease.GoldenPath != copyDB.GoldenPath {
		t.Errorf("final write after disconnect lost golden path: %q", lease.GoldenPath)
	}
	if got := readSeedMarker(t, copyDB.DBPath); got != "golden-seed" {
		t.Fatal(got)
	}
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}
	retry, err := d.provision(t.Context(), a, cfg, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Database.DBPath != copyDB.DBPath || readSeedMarker(t, copyDB.DBPath) != "golden-seed" {
		t.Fatal("retry did not reuse the copy")
	}
	if _, err := d.remove(t.Context(), *mustLease(t, d, a.WorktreePath), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copyDB.DBPath); !os.IsNotExist(err) {
		t.Fatalf("copy after clean: %v", err)
	}
	t.Logf("reused %s without seed; clean removed it", copyDB.DBName)
}

// A retry after a lost provisioning result must not take a later worktree's spare.
func TestMySQLInterruptedHydrate(t *testing.T) {
	addr := os.Getenv("ARBOVEIL_TEST_MYSQL")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_MYSQL to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	conn, err := sql.Open("mysql", "root@tcp("+addr+")/")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
	d, checkout := hydrationWorktrees(t)
	a, b, c := checkout("orders"), checkout("basket"), checkout("payment")
	env := fmt.Sprintf("DB_DATABASE=%s\nDB_HOST=%s\nDB_PORT=%s\n", base, host, port)
	if err := os.WriteFile(filepath.Join(a.MainRepoPath, ".env"), []byte(env), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "shop", Env: config.EnvConfig{Files: []string{".env"}}, Database: config.DatabaseConfig{Mode: "mysql", EnvKey: "DB_DATABASE", MigrateCmd: "node migrate.js"}}
	for _, wt := range []*gitwt.Info{a, b, c} {
		if err := os.WriteFile(filepath.Join(wt.WorktreePath, "migrate.js"), []byte(`require('child_process').execFileSync('mariadb',['--no-defaults','-h127.0.0.1','-P'+process.env.DB_PORT,'-uroot',process.env.DB_DATABASE],{input:'CREATE TABLE orders(id INT PRIMARY KEY);'})`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	original := interruptHydrate(t, d, a, cfg)
	if _, err := d.provision(t.Context(), b, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	spare := d.standbys.WaitForRefill(b.MainRepoPath, cfg.Project)
	if spare == "" {
		t.Fatal("no spare after basket setup")
	}
	retry, err := d.provision(t.Context(), a, cfg, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Database.DBName != original.DBName || retry.Database.Warm {
		t.Errorf("retry got %+v instead of %s", retry.Database, original.DBName)
	}
	claimed := interruptHydrate(t, d, c, cfg)
	if !claimed.Warm || claimed.DBName != spare {
		t.Errorf("next claimant got %+v instead of %s", claimed, spare)
	}
	var rows int
	if err := conn.QueryRow("SELECT COUNT(*) FROM `" + spare + "`.orders").Scan(&rows); err != nil {
		t.Fatalf("interrupted claim lost migrated spare: %v", err)
	}
	for _, wt := range []*gitwt.Info{a, c, b} {
		if _, err := d.remove(t.Context(), *mustLease(t, d, wt.WorktreePath), false); err != nil {
			t.Fatal(err)
		}
	}
	var remaining int
	if err := conn.QueryRow("SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name IN (?, ?)", original.DBName, spare).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("after clean: %d remaining, error %v", remaining, err)
	}
	t.Logf("retry kept %s; payment claimed %s; after clean %d remain", retry.Database.DBName, spare, remaining)
}
