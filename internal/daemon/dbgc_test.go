package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/redact"
)

// gcFixture is a daemon with its own state.db and one tracked target on a disposable server.
func gcFixture(t *testing.T, envName, driver, mode string, dsn func(addr string) string) (*Daemon, *sql.DB, state.DBTarget) {
	t.Helper()
	addr := os.Getenv(envName)
	if addr == "" {
		t.Skip("set " + envName + " to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	admin, err := sql.Open(driver, dsn(addr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
	repo := t.TempDir()
	user := "root"
	if mode == "pg-template" {
		user = "postgres"
	}
	env := fmt.Sprintf("DB_DATABASE=%s\nDB_HOST=%s\nDB_PORT=%s\nDB_USERNAME=%s\n", base, host, port, user)
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d := &Daemon{store: store, masker: redact.NewMasker(), gitContext: context.Background()}
	d.meta.PID, d.meta.StartedAt = os.Getpid(), "now"
	o := db.Options{Project: "shop", MainRepoRoot: repo, MainEnv: map[string]string{"DB_HOST": host, "DB_PORT": port, "DB_DATABASE": base, "DB_USERNAME": user}}
	o.Config.Mode, o.Config.EnvKey = mode, "DB_DATABASE"
	endpoint, err := db.Endpoint(o)
	if err != nil {
		t.Fatal(err)
	}
	target := state.DBTarget{Endpoint: endpoint, Base: base, Mode: mode, Project: "shop", MainRepoPath: repo, Key: "DB_DATABASE", Files: []string{".env"}}
	if err := store.TrackDBTarget(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	return d, admin, target
}

func create(t *testing.T, admin *sql.DB, quote, name string) {
	t.Helper()
	if _, err := admin.Exec("CREATE DATABASE " + quote + name + quote); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + quote + name + quote) })
}

// ownDatabase records a PostgreSQL database as one this daemon created.
func ownDatabase(t *testing.T, d *Daemon, admin *sql.DB, target state.DBTarget, name string) {
	t.Helper()
	var oid string
	if err := admin.QueryRow(`SELECT oid::text FROM pg_database WHERE datname = $1`, name).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RecordOwned(t.Context(), target.Endpoint, target.Base, name, oid); err != nil {
		t.Fatal(err)
	}
}

// Intent (database collection): gc --db and the hourly pass remove only unpinned templates and crashed
// staging databases that arboveil recorded creating, and a preview writes nothing.
func TestCollectPostgresDatabases(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_POSTGRES", "pgx", "pg-template", func(addr string) string {
		return "postgres://postgres@" + addr + "/postgres?sslmode=disable"
	})
	ctx := t.Context()
	leased := db.SanitizeDBName(target.Base, "tpl_11111111")
	older := db.SanitizeDBName(target.Base, "tpl_22222222")
	newer := db.SanitizeDBName(target.Base, "tpl_33333333")
	stage := db.SanitizeDBName(target.Base, "stg_44444444")
	// Named like a crashed build, but someone else's.
	lookalike := db.SanitizeDBName(target.Base, "stg_deadbeef")
	for _, name := range []string{leased, older, newer, stage, lookalike} {
		create(t, admin, `"`, name)
	}
	for _, name := range []string{leased, older, newer, stage} {
		ownDatabase(t, d, admin, target, name)
	}
	wt := t.TempDir()
	if _, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{WorktreePath: wt, MainRepoPath: target.MainRepoPath, Project: "shop", Slug: "feat", DBMode: "pg-template", DBName: db.SanitizeDBName(target.Base, "feat")}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PinTemplate(ctx, wt, target.Endpoint, leased); err != nil {
		t.Fatal(err)
	}
	// newer was used after older, both long ago.
	raw, err := sql.Open("sqlite", d.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for name, at := range map[string]int{older: 1000, newer: 2000} {
		if _, err := raw.Exec(`UPDATE db_owned SET last_used=? WHERE name=?`, at, name); err != nil {
			t.Fatal(err)
		}
	}
	collect := func(q DBGCRequest, automatic bool) []string {
		t.Helper()
		out, err := d.collectDatabases(ctx, q, automatic)
		if err != nil || len(out.Skipped) != 1 || out.Skipped[0].Name != lookalike {
			t.Fatalf("collect: %v %+v", err, out.Skipped)
		}
		slices.Sort(out.Removed)
		return out.Removed
	}
	want := func(names ...string) []string { slices.Sort(names); return names }

	if got := collect(DBGCRequest{DryRun: true}, false); !slices.Equal(got, want(older, newer, stage)) {
		t.Fatalf("dry run = %v", got)
	}
	// Both templates are older than a day, the staging database is abandoned.
	if got := collect(DBGCRequest{KeepTemplates: 1}, false); !slices.Equal(got, want(older, stage)) {
		t.Fatalf("keep one = %v", got)
	}
	// A template just used is inside the hourly pass's grace period.
	recent := db.SanitizeDBName(target.Base, "tpl_55555555")
	create(t, admin, `"`, recent)
	ownDatabase(t, d, admin, target, recent)
	if got := collect(DBGCRequest{}, true); !slices.Equal(got, want(newer)) {
		t.Fatalf("hourly pass = %v", got)
	}
	var left int
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname IN ($1,$2,$3)`, leased, recent, lookalike).Scan(&left); err != nil || left != 3 {
		t.Fatalf("leased, recent and unrecorded databases left = %d, %v", left, err)
	}

	// A target whose settings now name another database is left alone.
	if err := os.WriteFile(filepath.Join(target.MainRepoPath, ".env"), []byte("DB_DATABASE=other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := d.collectDatabases(ctx, DBGCRequest{}, false)
	if err != nil || len(out.Removed) != 0 || len(out.Skipped) != 1 {
		t.Fatalf("changed settings: %+v %v", out, err)
	}
}

// Intent (database collection): only a stopped daemon's spares are abandoned, and one somebody is
// connected to stays.
func TestCollectAbandonedMySQLSpares(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_MYSQL", "mysql", "mysql", func(addr string) string { return "root@tcp(" + addr + ")/" })
	ctx := t.Context()
	dead := db.SanitizeDBName(target.Base, "warm_aaaa")
	mine := db.SanitizeDBName(target.Base, "warm_bbbb")
	unrecorded := db.SanitizeDBName(target.Base, "warm_cccc")
	busy := db.SanitizeDBName(target.Base, "warm_dddd")
	for _, name := range []string{dead, mine, unrecorded, busy} {
		create(t, admin, "`", name)
	}
	for name, owner := range map[string]string{dead: "1@earlier", mine: d.dbOwner(), busy: "1@earlier"} {
		if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, name, owner); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "USE `"+busy+"`"); err != nil {
		t.Fatal(err)
	}
	out, err := d.collectDatabases(ctx, DBGCRequest{}, true)
	if err != nil || !slices.Equal(out.Removed, []string{dead}) || len(out.Skipped) != 1 || out.Skipped[0].Name != busy {
		t.Fatalf("collect = %+v, %v", out, err)
	}
	var left int
	if err := admin.QueryRow(`SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME IN (?,?,?,?)`, dead, mine, unrecorded, busy).Scan(&left); err != nil || left != 3 {
		t.Fatalf("databases left = %d, %v", left, err)
	}
}

// Intent (database collection): a leased worktree's template stays through hydrate and db reset, and is
// collected once no lease was made from it.
func TestLeasedTemplateIsPinned(t *testing.T) {
	addr := os.Getenv("ARBOVEIL_TEST_POSTGRES")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_POSTGRES to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	admin, err := sql.Open("pgx", "postgres://postgres@"+addr+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
	names := func() []string {
		t.Helper()
		rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname LIKE $1 ORDER BY 1`, base+"%")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			out = append(out, name)
		}
		return out
	}
	t.Cleanup(func() {
		for _, name := range names() {
			_, _ = admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
		}
	})
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	env := fmt.Sprintf("DB_DATABASE=%s\nDB_HOST=%s\nDB_PORT=%s\nDB_USERNAME=postgres\n", base, host, port)
	if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "shop", Env: config.EnvConfig{Files: []string{".env"}}, Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DB_DATABASE", MigrateCmd: "echo migrated"}}
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	built := names()
	if len(built) != 2 {
		t.Fatalf("hydrate left %v, want a clone and a template", built)
	}
	collect := func() []string {
		t.Helper()
		out, err := d.collectDatabases(t.Context(), DBGCRequest{}, false)
		if err != nil || len(out.Skipped) != 0 {
			t.Fatalf("collect: %v %+v", err, out.Skipped)
		}
		return out.Removed
	}
	if got := collect(); len(got) != 0 {
		t.Fatalf("collected a leased template: %v", got)
	}
	body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if got := collect(); len(got) != 0 {
		t.Fatalf("collected the reset lease's template: %v", got)
	}
	if _, err := d.remove(t.Context(), *mustLease(t, d, wt.WorktreePath), false); err != nil {
		t.Fatal(err)
	}
	if got := collect(); len(got) != 1 || len(names()) != 0 {
		t.Fatalf("after clean: collected %v, left %v", got, names())
	}
}

// Intent (database collection): --dry-run previews; an orphaned lease and its database stay.
func TestDBGCPreviewKeepsOrphanedLeases(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup"}}
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	lease := mustLease(t, d, wt.WorktreePath)
	runGit(t, wt.MainRepoPath, "worktree", "remove", "--force", wt.WorktreePath)
	w := httptest.NewRecorder()
	d.handleDBGC(w, httptest.NewRequest(http.MethodPost, "/db/gc", strings.NewReader(`{"dry_run":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	if mustLease(t, d, lease.WorktreePath).DBName != lease.DBName {
		t.Fatal("a preview removed an orphaned lease")
	}
}

// Intent (companion variables): a process started for a worktree inherits no variable that still names
// the main database, including one no env file holds.
func TestHydrateIsolatesInheritedDatabaseVars(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DATABASE_URL"}}
	h, err := d.provision(t.Context(), wt, cfg, "", false, []string{"DIRECT_URL=file:./dev.db", "DB_DATABASE=dev.db"})
	if err != nil {
		t.Fatal(err)
	}
	clone := h.Database.DBPath
	if h.MergedEnv["DIRECT_URL"] != "file:"+filepath.ToSlash(clone) || h.MergedEnv["DB_DATABASE"] != clone {
		t.Fatalf("inherited variables still name the main database: %q %q, clone %q", h.MergedEnv["DIRECT_URL"], h.MergedEnv["DB_DATABASE"], clone)
	}
}

// Intent (verified targets): settings that no longer derive a lease's database name another base, which
// collection must not adopt.
func TestSyncTargetsSkipsAChangedBase(t *testing.T) {
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d := &Daemon{store: store, masker: redact.NewMasker()}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("DB_DATABASE=other\nDB_HOST=127.0.0.1\nDB_PORT=5432\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lease, err := store.UpsertWorktree(t.Context(), state.WorktreeRecord{
		WorktreePath: t.TempDir(), MainRepoPath: repo, Project: "shop", Slug: "feat", DBMode: "pg-template", DBName: db.SanitizeDBName("shop", "feat"),
		Source: &state.CleanupSource{Files: []string{".env"}, Key: "DB_DATABASE", Endpoint: "127.0.0.1:5432"},
	})
	if err != nil {
		t.Fatal(err)
	}
	targets, err := d.syncTargets(t.Context(), []state.WorktreeRecord{lease}, false)
	if err != nil || len(targets) != 0 {
		t.Fatalf("adopted %+v, %v", targets, err)
	}
}
