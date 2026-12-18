package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

// disposablePostgres opens an admin connection to a disposable loopback PostgreSQL server and
// returns Options that point a pg-template worktree at a unique base database.
func disposablePostgres(t *testing.T) (*sql.DB, Options) {
	t.Helper()
	addr := os.Getenv("ARBOVEIL_TEST_POSTGRES")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_POSTGRES and ARBOVEIL_TEST_POSTGRES_PASSWORD to a disposable loopback PostgreSQL server")
	}
	host, port, e := net.SplitHostPort(addr)
	if e != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	password := os.Getenv("ARBOVEIL_TEST_POSTGRES_PASSWORD")
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%s", hex.EncodeToString(id[:]))
	admin, e := sql.Open("pgx", fmt.Sprintf("postgres://postgres:%s@%s/postgres?sslmode=disable", password, addr))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { admin.Close() })
	opts := Options{
		Config:       config.DatabaseConfig{Mode: "pg-template", EnvKey: "DB_DATABASE"},
		MainEnv:      map[string]string{"DB_DATABASE": base, "DB_HOST": host, "DB_PORT": port, "DB_USERNAME": "postgres", "DB_PASSWORD": password},
		MainRepoRoot: t.TempDir(),
		WorktreeRoot: t.TempDir(),
		Project:      "shop",
		Slug:         "checkout",
	}
	return admin, opts
}

// Intent: PRD FR-8 PostgreSQL isolation. Provision, reset and drop a pg-template clone on a real server.
func TestPostgresPgTemplateProvisionResetDrop(t *testing.T) {
	admin, o := disposablePostgres(t)
	ctx := context.Background()
	password := o.MainEnv["DB_PASSWORD"]
	addr := o.MainEnv["DB_HOST"] + ":" + o.MainEnv["DB_PORT"]
	tplDB := SanitizeDBName(o.MainEnv["DB_DATABASE"], "tpl_"+computeMigrationHash(o.MainRepoRoot))
	wantClone := SanitizeDBName(o.MainEnv["DB_DATABASE"], o.Slug)

	t.Cleanup(func() {
		if _, e := admin.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, tplDB)); e != nil {
			t.Error(e)
		}
	})
	dbExists := func(name string) bool {
		t.Helper()
		var n int
		if e := admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n == 1
	}
	openDB := func(name string) *sql.DB {
		t.Helper()
		c, e := sql.Open("pgx", fmt.Sprintf("postgres://postgres:%s@%s/%s?sslmode=disable", password, addr, name))
		if e != nil {
			t.Fatal(e)
		}
		return c
	}

	first, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.DBName != wantClone || first.TemplateDB != tplDB {
		t.Fatalf("provision returned clone %q template %q, want %q %q", first.DBName, first.TemplateDB, wantClone, tplDB)
	}
	if !dbExists(tplDB) || !dbExists(wantClone) {
		t.Fatal("expected template and clone databases after provision")
	}

	// Write a marker into the clone and keep a connection open through the reset, so the reset
	// must terminate it before dropping the database.
	clone := openDB(wantClone)
	defer clone.Close()
	if _, e := clone.ExecContext(ctx, `CREATE TABLE marker (id int)`); e != nil {
		t.Fatal(e)
	}

	reset, err := Provision(ctx, o, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reset.Reset || reset.DBName != wantClone {
		t.Fatalf("reset returned %+v, want Reset true for %q", reset, wantClone)
	}
	// to_regclass resolves in the connected database, so the probe must connect to the clone itself.
	var marker sql.NullString
	probe := openDB(wantClone)
	defer probe.Close()
	if e := probe.QueryRowContext(ctx, `SELECT to_regclass('marker')::text`).Scan(&marker); e != nil {
		t.Fatal(e)
	}
	if marker.Valid {
		t.Fatalf("reset kept the marker table; clone was not recreated from the template")
	}

	if err := Drop(ctx, o, wantClone, ""); err != nil {
		t.Fatal(err)
	}
	if dbExists(wantClone) {
		t.Fatal("clone still exists after drop")
	}
	if !dbExists(tplDB) {
		t.Fatal("drop removed the template database")
	}
}
