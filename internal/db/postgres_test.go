package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

// The expected hash is sha256 over the migration's relative path followed by its bytes, computed outside Go
// (sha256sum over those bytes, first eight hex characters). Deriving it with computeMigrationHash would let a
// regression in that function match itself.
const (
	widgetsMigrationPath = "database/migrations/001_widgets.sql"
	widgetsMigrationSQL  = "CREATE TABLE widgets (id int PRIMARY KEY, name text);\nINSERT INTO widgets (id, name) VALUES (1, 'seed');\n"
	widgetsMigrationHash = "dd34cbcf"
)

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

	repo := t.TempDir()
	migrationFile := filepath.Join(repo, filepath.FromSlash(widgetsMigrationPath))
	if e := os.MkdirAll(filepath.Dir(migrationFile), 0o755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(migrationFile, []byte(widgetsMigrationSQL), 0o644); e != nil {
		t.Fatal(e)
	}

	opts := Options{
		Config: config.DatabaseConfig{
			Mode:       "pg-template",
			EnvKey:     "DB_DATABASE",
			MigrateCmd: `psql -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$DB_PORT" -U postgres -d "$DB_DATABASE" -f ` + widgetsMigrationPath,
		},
		MainEnv: map[string]string{
			"DB_DATABASE": base,
			"DB_HOST":     host,
			"DB_PORT":     port,
			"DB_USERNAME": "postgres",
			"DB_PASSWORD": password,
			"PGPASSWORD":  password,
		},
		MainRepoRoot: repo,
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
	tplDB := SanitizeDBName(o.MainEnv["DB_DATABASE"], "tpl_"+widgetsMigrationHash)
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
		c, e := sql.Open("pgx", fmt.Sprintf("postgres://postgres:%s@%s/%s?sslmode=disable", password, addr, name))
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
	if first.DBName != wantClone || first.TemplateDB != tplDB {
		t.Fatalf("provision returned clone %q template %q, want %q %q", first.DBName, first.TemplateDB, wantClone, tplDB)
	}
	if !dbExists(tplDB) || !dbExists(wantClone) {
		t.Fatal("expected template and clone databases after provision")
	}
	requireSeededClone(wantClone)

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
