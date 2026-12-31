package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	_ "modernc.org/sqlite"
)

// Verifies SQLite Online Backup API under active WAL writes, per-worktree isolation, db reset, and safe teardown.
func TestSQLiteOnlineBackupUnderActiveWALWritesAndReset(t *testing.T) {
	mainDir := t.TempDir()
	wt1 := t.TempDir()
	wt2 := t.TempDir()
	// A Windows runner can supply a lowercase drive while Git metadata uses uppercase.
	if v := filepath.VolumeName(wt1); len(v) == 2 && v[1] == ':' {
		wt1 = strings.ToLower(v) + wt1[len(v):]
	}

	goldenPath := filepath.Join(mainDir, "database.sqlite")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", filepath.ToSlash(goldenPath))
	goldenDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer goldenDB.Close()

	if _, err := goldenDB.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		if _, err := goldenDB.Exec(`INSERT INTO items (name) VALUES (?)`, fmt.Sprintf("golden-%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	// Start concurrent WAL writes on the golden DB while cloning both worktrees.
	stopWriter := make(chan struct{})
	progressCh := make(chan int64, 1)
	writerErr := make(chan error, 1)
	var liveWrites atomic.Int64
	var wg sync.WaitGroup
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() { close(stopWriter) })
		wg.Wait()
	}
	defer stop()

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(writerErr)
		for i := int64(1); ; i++ {
			select {
			case <-stopWriter:
				return
			default:
			}
			if _, err := goldenDB.Exec(`INSERT INTO items (name) VALUES (?)`, fmt.Sprintf("live-wal-%d", i)); err != nil {
				writerErr <- err
				return
			}
			liveWrites.Store(i)
			select {
			case progressCh <- i:
			default:
			}
		}
	}()

	waitForWrite := func(step string, after int64) {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for liveWrites.Load() <= after {
			select {
			case err, ok := <-writerErr:
				if ok && err != nil {
					t.Fatalf("concurrent WAL writer failed %s: %v", step, err)
				}
				t.Fatalf("concurrent WAL writer exited without progress %s (writes=%d)", step, liveWrites.Load())
			case n := <-progressCh:
				if n > after {
					return
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for WAL write progress %s (writes=%d)", step, liveWrites.Load())
			}
		}
	}

	waitForWrite("before backup", 0)
	writesBeforeProvision := liveWrites.Load()

	ctx := context.Background()
	cfg := config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE", GoldenPath: "database.sqlite"}

	res1, err := Provision(ctx, Options{MainRepoRoot: mainDir, WorktreeRoot: wt1, Project: "demo", Slug: "wt-alpha", Config: cfg}, false)
	if err != nil {
		t.Fatalf("Provision wt1 failed: %v", err)
	}
	res2, err := Provision(ctx, Options{MainRepoRoot: mainDir, WorktreeRoot: wt2, Project: "demo", Slug: "wt-beta", Config: cfg}, false)
	if err != nil {
		t.Fatalf("Provision wt2 failed: %v", err)
	}

	waitForWrite("during backup exercise", writesBeforeProvision)
	stop()
	if err := <-writerErr; err != nil {
		t.Fatalf("concurrent WAL writer failed: %v", err)
	}
	totalLiveWrites := liveWrites.Load()
	var persistedLive int64
	if err := goldenDB.QueryRow(`SELECT COUNT(*) FROM items WHERE name LIKE 'live-wal-%'`).Scan(&persistedLive); err != nil {
		t.Fatalf("count live WAL writes in golden DB: %v", err)
	}
	if persistedLive != totalLiveWrites || persistedLive <= writesBeforeProvision {
		t.Fatalf("expected persisted live WAL writes to match progress: persisted=%d total=%d before=%d", persistedLive, totalLiveWrites, writesBeforeProvision)
	}

	// Both clones and golden must pass PRAGMA integrity_check = ok.
	for name, p := range map[string]string{"golden": goldenPath, "wt1": res1.DBPath, "wt2": res2.DBPath} {
		assertSQLiteIntegrityOK(t, name, p)
	}

	// Mutate wt1 independently and verify wt2 and golden are unaffected.
	db1 := openSQLite(t, res1.DBPath)
	if _, err := db1.Exec(`INSERT INTO items (name) VALUES ('only-in-wt1')`); err != nil {
		t.Fatal(err)
	}
	_ = db1.Close()

	db2 := openSQLite(t, res2.DBPath)
	var cnt int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM items WHERE name = 'only-in-wt1'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	_ = db2.Close()
	if cnt != 0 {
		t.Fatalf("isolation violation: wt1 write appeared in wt2")
	}

	// Run db reset on wt1 and verify 'only-in-wt1' disappears while golden rows are intact.
	resetRes, err := Provision(ctx, Options{MainRepoRoot: mainDir, WorktreeRoot: wt1, Project: "demo", Slug: "wt-alpha", Config: cfg}, true)
	if err != nil {
		t.Fatalf("db reset failed: %v", err)
	}
	if !resetRes.Reset {
		t.Fatalf("expected Reset=true")
	}
	assertSQLiteIntegrityOK(t, "wt1-after-reset", resetRes.DBPath)
	db1After := openSQLite(t, resetRes.DBPath)
	if err := db1After.QueryRow(`SELECT COUNT(*) FROM items WHERE name = 'only-in-wt1'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	var total int
	if err := db1After.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	_ = db1After.Close()
	if cnt != 0 || total < 20 {
		t.Fatalf("expected reset DB to drop wt1 mutation and keep >=20 golden rows, got cnt=%d total=%d", cnt, total)
	}

	opts := Options{MainRepoRoot: mainDir, WorktreeRoot: wt1, Project: "demo", Slug: "wt-alpha", Config: cfg}
	if err := Drop(ctx, opts, res2.DBName, res2.DBPath); err == nil {
		t.Fatal("Drop accepted a clone belonging to another worktree")
	}
	assertSQLiteIntegrityOK(t, "wt2-after-refusal", res2.DBPath)
	if err := Drop(ctx, opts, res1.DBName, res1.DBPath); err != nil {
		t.Fatalf("Drop failed: %v", err)
	}
	if _, err := os.Stat(res1.DBPath); !os.IsNotExist(err) {
		t.Fatalf("expected Drop to remove worktree DB file %s", res1.DBPath)
	}
	assertSQLiteIntegrityOK(t, "golden-after-drop", goldenPath)
}

// Verifies SQL identifier safety and _av_ ownership marker preservation under long base and slug names.
func TestSanitizeDBNameSafety(t *testing.T) {
	cases := [][2]string{
		{"My-App; DROP TABLE users;--", "feat/Auth-2026-Long-Branch-Name-Exceeding-Sixty-Three-Characters"},
		{"very_long_enterprise_application_database_name_exceeding_fifty_chars", "feat-a"},
	}
	for _, tc := range cases {
		got := SanitizeDBName(tc[0], tc[1])
		if len(got) > 63 {
			t.Fatalf("DB identifier exceeds 63 chars: len=%d val=%q", len(got), got)
		}
		if err := assertValidIdent(got); err != nil {
			t.Fatalf("SanitizeDBName produced invalid SQL identifier %q: %v", got, err)
		}
		if !strings.Contains(got, "_av_") {
			t.Fatalf("expected _av_ ownership marker preserved in %q", got)
		}
	}
}

// Verifies migrateEnv rewrites URL-shaped DATABASE_URL/env_key values and mysqlAdminDSN parses URL-shaped env_key values.
func TestMigrateEnvAndMySQLAdminDSNURLHandling(t *testing.T) {
	mainEnv := map[string]string{
		"DATABASE_URL": "postgres://dev:secret@127.0.0.1:5432/prodlike?sslmode=disable",
		"DB_DATABASE":  "prodlike",
	}
	// Staging template migration with env_key=DB_DATABASE must ALSO rewrite DATABASE_URL to staging DB.
	migEnv := migrateEnv("pg-template", "DB_DATABASE", "prodlike_av_stg_1234", "127.0.0.1:5432", mainEnv, nil)
	if migEnv["DATABASE_URL"] != "postgres://dev:secret@127.0.0.1:5432/prodlike_av_stg_1234?sslmode=disable" {
		t.Fatalf("expected DATABASE_URL rewritten to staging DB, got %q", migEnv["DATABASE_URL"])
	}
	if migEnv["DB_DATABASE"] != "prodlike_av_stg_1234" {
		t.Fatalf("expected DB_DATABASE=prodlike_av_stg_1234, got %q", migEnv["DB_DATABASE"])
	}

	// With env_key=DATABASE_URL, env_key must remain a rewritten URL, never a bare DB name.
	migEnvURL := migrateEnv("pg-template", "DATABASE_URL", "prodlike_av_wt_1", "127.0.0.1:5432", mainEnv, nil)
	if migEnvURL["DATABASE_URL"] != "postgres://dev:secret@127.0.0.1:5432/prodlike_av_wt_1?sslmode=disable" {
		t.Fatalf("expected env_key=DATABASE_URL kept as rewritten URL, got %q", migEnvURL["DATABASE_URL"])
	}

	// mysqlAdminDSN must extract baseDB and host:port from a URL-shaped env_key instead of using the whole URL as baseDB.
	dsn, baseDB, err := mysqlAdminDSN(Options{
		Project: "demo",
		Config:  config.DatabaseConfig{Mode: "mysql-pool", EnvKey: "DATABASE_URL"},
		MainEnv: map[string]string{"DATABASE_URL": "mysql://alice:pw@127.0.0.1:3307/shop_main"},
	})
	if err != nil {
		t.Fatalf("mysqlAdminDSN failed: %v", err)
	}
	if baseDB != "shop_main" {
		t.Fatalf("expected baseDB=shop_main, got %q", baseDB)
	}
	if !strings.Contains(dsn, "127.0.0.1:3307") || !strings.Contains(dsn, "alice:pw") {
		t.Fatalf("unexpected MySQL admin DSN: %q", dsn)
	}
}

func openSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)", filepath.ToSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func assertSQLiteIntegrityOK(t *testing.T, label, path string) {
	t.Helper()
	d := openSQLite(t, path)
	defer d.Close()
	var res string
	if err := d.QueryRow(`PRAGMA integrity_check;`).Scan(&res); err != nil {
		t.Fatalf("%s integrity_check query failed: %v", label, err)
	}
	if res != "ok" {
		t.Fatalf("%s failed PRAGMA integrity_check: got %q", label, res)
	}
}
