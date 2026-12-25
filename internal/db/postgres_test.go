package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

const (
	widgetsMigrationPath = "database/migrations/001_widgets.sql"
	widgetsMigrationSQL  = "CREATE TABLE widgets (id int PRIMARY KEY, name text);\nINSERT INTO widgets (id, name) VALUES (1, 'seed');\n"
)

func disposablePostgres(t *testing.T) (*sql.DB, Options) {
	t.Helper()
	return postgresAt(t, "ARBOVEIL_TEST_POSTGRES")
}

func postgresAt(t *testing.T, variable string) (*sql.DB, Options) {
	t.Helper()
	addr := os.Getenv(variable)
	if addr == "" {
		t.Skip("set " + variable + " to a disposable loopback PostgreSQL server that trusts local connections")
	}
	host, port, e := net.SplitHostPort(addr)
	if e != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%s", hex.EncodeToString(id[:]))
	admin, e := sql.Open("pgx", fmt.Sprintf("postgres://postgres@%s/postgres?sslmode=disable", addr))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { admin.Close() })

	wt := t.TempDir()
	writeFile(t, wt, widgetsMigrationPath, widgetsMigrationSQL)

	opts := Options{
		Config: config.DatabaseConfig{
			Mode:   "pg-template",
			EnvKey: "DB_DATABASE",
		},
		MainEnv: map[string]string{
			"DB_DATABASE": base,
			"DB_HOST":     host,
			"DB_PORT":     port,
			"DB_USERNAME": "postgres",
		},
		MainRepoRoot: t.TempDir(),
		WorktreeRoot: wt,
		Project:      "shop",
		Slug:         "checkout",
		Ledger:       memoryLedger{},
	}
	return admin, withHelper(opts, "pgx")
}

// Intent: PRD FR-8 PostgreSQL isolation. Provision, reset and drop a pg-template clone on a real server.
func TestPostgresPgTemplateProvisionResetDrop(t *testing.T) {
	admin, o := disposablePostgres(t)
	ctx := context.Background()
	addr := o.MainEnv["DB_HOST"] + ":" + o.MainEnv["DB_PORT"]
	var tplDB string
	wantClone := SanitizeDBName(o.MainEnv["DB_DATABASE"], o.Slug)

	t.Cleanup(func() {
		if _, e := admin.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, tplDB)); e != nil {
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
		c, e := sql.Open("pgx", fmt.Sprintf("postgres://postgres@%s/%s?sslmode=disable", addr, name))
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	// The seeded row proves the template migration ran and that the clone was cloned from it.
	requireSeededClone := func(name string) {
		t.Helper()
		c := openDB(name)
		defer c.Close()
		var label string
		if e := c.QueryRowContext(ctx, `SELECT name FROM widgets WHERE id = 1`).Scan(&label); e != nil {
			t.Fatalf("clone %s lacks the migrated widgets row: %v", name, e)
		}
		if label != "seed" {
			t.Fatalf("clone %s widgets row = %q, want seed", name, label)
		}
	}

	first, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	tplDB = first.TemplateDB
	if first.DBName != wantClone || !strings.HasPrefix(tplDB, o.MainEnv["DB_DATABASE"]+"_av_tpl_") {
		t.Fatalf("provision returned clone %q template %q, want clone %q and a template of the base", first.DBName, tplDB, wantClone)
	}
	if !dbExists(tplDB) || !dbExists(wantClone) {
		t.Fatal("expected template and clone databases after provision")
	}
	requireSeededClone(wantClone)

	// An identical worktree reuses the template; one edited migration means another.
	twin := o
	twin.Slug, twin.WorktreeRoot = "twin", t.TempDir()
	writeFile(t, twin.WorktreeRoot, widgetsMigrationPath, widgetsMigrationSQL)
	same, err := Provision(ctx, twin, false)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, twin.WorktreeRoot, widgetsMigrationPath, widgetsMigrationSQL+";CREATE TABLE extra (id int)")
	edited, err := Provision(ctx, twin, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, name := range []string{same.DBName, edited.TemplateDB} {
			if _, e := admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name)); e != nil {
				t.Error(e)
			}
		}
	})
	if same.TemplateDB != tplDB || edited.TemplateDB == tplDB {
		t.Fatalf("templates: first %q, identical %q, edited %q", tplDB, same.TemplateDB, edited.TemplateDB)
	}
	// A reused clone was not made from anything, so it must not claim a template.
	reused, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	if reused.TemplateDB != "" || reused.Rebuilt {
		t.Fatalf("reused clone reported %+v", reused)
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
	requireSeededClone(wantClone)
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
