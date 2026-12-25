package daemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
	if err != nil {
		t.Fatal(err)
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

// Intent: v0.3 plan part 2, "gc --db [--keep-templates N] [--dry-run]" and hourly pruning of unreferenced
// templates and crashed staging databases.
func TestCollectPostgresDatabases(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_POSTGRES", "pgx", "pg-template", func(addr string) string {
		return "postgres://postgres@" + addr + "/postgres?sslmode=disable"
	})
	ctx := t.Context()
	leased := db.SanitizeDBName(target.Base, "tpl_11111111")
	older := db.SanitizeDBName(target.Base, "tpl_22222222")
	newer := db.SanitizeDBName(target.Base, "tpl_33333333")
	stage := db.SanitizeDBName(target.Base, "stg_44444444")
	for _, name := range []string{leased, older, newer, stage} {
		create(t, admin, `"`, name)
	}
	wt := t.TempDir()
	if _, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{WorktreePath: wt, MainRepoPath: target.MainRepoPath, Project: "shop", Slug: "feat", DBMode: "pg-template", DBName: db.SanitizeDBName(target.Base, "feat")}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.UseTemplate(ctx, wt, target.Endpoint, leased); err != nil {
		t.Fatal(err)
	}
	// newer was used after older, both long ago.
	raw, err := sql.Open("sqlite", d.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for name, at := range map[string]int{older: 1000, newer: 2000} {
		if _, err := raw.Exec(`INSERT INTO db_templates(endpoint,name,last_used) VALUES(?,?,?)`, target.Endpoint, name, at); err != nil {
			t.Fatal(err)
		}
	}
	collect := func(q DBGCRequest, automatic bool) []string {
		t.Helper()
		out, err := d.collectDatabases(ctx, q, automatic)
		if err != nil || len(out.Skipped) != 0 {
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
	// A template first seen now is inside the hourly pass's grace period.
	recent := db.SanitizeDBName(target.Base, "tpl_55555555")
	create(t, admin, `"`, recent)
	if got := collect(DBGCRequest{}, true); !slices.Equal(got, want(newer)) {
		t.Fatalf("hourly pass = %v", got)
	}
	var left int
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname IN ($1,$2)`, leased, recent).Scan(&left); err != nil || left != 2 {
		t.Fatalf("leased and recent templates left = %d, %v", left, err)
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

// Intent: v0.3 plan part 2, crashed _av_warm_* databases: only a stopped daemon's spares are abandoned.
func TestCollectAbandonedMySQLSpares(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_MYSQL", "mysql", "mysql", func(addr string) string { return "root@tcp(" + addr + ")/" })
	ctx := t.Context()
	dead := db.SanitizeDBName(target.Base, "warm_aaaa")
	mine := db.SanitizeDBName(target.Base, "warm_bbbb")
	unrecorded := db.SanitizeDBName(target.Base, "warm_cccc")
	for _, name := range []string{dead, mine, unrecorded} {
		create(t, admin, "`", name)
	}
	for name, owner := range map[string]string{dead: "1@earlier", mine: d.dbOwner()} {
		if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, name, owner); err != nil {
			t.Fatal(err)
		}
	}
	out, err := d.collectDatabases(ctx, DBGCRequest{}, true)
	if err != nil || !slices.Equal(out.Removed, []string{dead}) {
		t.Fatalf("collect = %+v, %v", out, err)
	}
	var left int
	if err := admin.QueryRow(`SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME IN (?,?,?)`, dead, mine, unrecorded).Scan(&left); err != nil || left != 2 {
		t.Fatalf("databases left = %d, %v", left, err)
	}
}
