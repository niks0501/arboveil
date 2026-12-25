package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
)

// TestMigrateHelper is the migrate_cmd of these tests, so one command works in cmd.exe and sh. It applies
// the SQL files under the directory it is run in to the database its environment names.
func TestMigrateHelper(t *testing.T) {
	driver := os.Getenv("ARBOVEIL_HELPER_DRIVER")
	if driver == "" {
		return
	}
	name, port := os.Getenv("DB_DATABASE"), os.Getenv("DB_PORT")
	dsn := name
	switch driver {
	case "pgx":
		dsn = fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable", port, name)
	case "mysql":
		dsn = fmt.Sprintf("root@tcp(127.0.0.1:%s)/%s", port, name)
	}
	files, err := filepath.Glob("database/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations in the working directory: %v", err)
	}
	c, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range strings.Split(string(body), ";") {
			if strings.TrimSpace(q) != "" {
				if _, err := c.Exec(q); err != nil {
					t.Fatalf("%s: %v", f, err)
				}
			}
		}
	}
}

// withHelper points o's migrate_cmd at TestMigrateHelper.
func withHelper(o Options, driver string) Options {
	o.Config.MigrateCmd = `"` + os.Args[0] + `" -test.run=TestMigrateHelper`
	o.CallerEnv = append(os.Environ(), "ARBOVEIL_HELPER_DRIVER="+driver)
	o.WorktreeEnv = o.MainEnv
	return o
}

func openDB(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	c, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func execSQL(t *testing.T, c *sql.DB, query string) {
	t.Helper()
	if _, err := c.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func queries(c *sql.DB, query string) bool {
	rows, err := c.Query(query)
	if err == nil {
		rows.Close()
	}
	return err == nil
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var coded *aperr.Error
	if !errors.As(err, &coded) || coded.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

// Intent: v0.3 plan part 2, "run migrate_cmd on SQLite in WorktreeRoot after clone", bootstrapping a new
// file when there is no golden one.
func TestSQLiteMigrateInWorktree(t *testing.T) {
	ctx := context.Background()
	main, wt := t.TempDir(), t.TempDir()
	o := withHelper(Options{MainRepoRoot: main, WorktreeRoot: wt, Project: "shop", Slug: "feat",
		Config: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE"}, MainEnv: map[string]string{}}, "sqlite")
	writeFile(t, wt, "database/migrations/1.sql", "CREATE TABLE widgets (id int)")

	res, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	clone := openDB(t, "sqlite", res.DBPath)
	if !queries(clone, "SELECT id FROM widgets") || res.GoldenPath != "" {
		t.Fatalf("bootstrapped clone lacks the branch's table, or names a golden file: %+v", res)
	}
	clone.Close()

	// With a golden file the clone holds its data and the branch's migration on top.
	golden := openDB(t, "sqlite", filepath.Join(main, "dev.db"))
	execSQL(t, golden, "CREATE TABLE seed (id int)")
	golden.Close()
	res, err = Provision(ctx, o, true)
	if err != nil {
		t.Fatal(err)
	}
	clone = openDB(t, "sqlite", res.DBPath)
	if !queries(clone, "SELECT id FROM seed") || !queries(clone, "SELECT id FROM widgets") {
		t.Fatal("clone lacks the golden data or the branch's migration")
	}
	clone.Close()
	golden = openDB(t, "sqlite", filepath.Join(main, "dev.db"))
	if queries(golden, "SELECT id FROM widgets") {
		t.Fatal("the migration reached the golden file")
	}
	golden.Close()

	// A failed migration leaves no half-built file for the next hydrate to reuse.
	writeFile(t, wt, "database/migrations/2.sql", "NOT SQL")
	_, err = Provision(ctx, o, true)
	requireCode(t, err, "SQLITE_MIGRATE_FAILED")
	if _, err := os.Stat(res.DBPath); !os.IsNotExist(err) {
		t.Fatalf("half-migrated clone left behind: %v", err)
	}
}

// Intent: v0.3 plan part 2, templates hashed and migrated per worktree, template_source and shadow databases.
func TestPostgresBranchMigrationsAndTemplateSource(t *testing.T) {
	admin, o := disposablePostgres(t)
	ctx := context.Background()
	base, port := o.MainEnv["DB_DATABASE"], o.MainEnv["DB_PORT"]
	dbDSN := func(name string) string {
		return fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable", port, name)
	}
	t.Cleanup(func() {
		rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname LIKE $1`, base+"%")
		if err != nil {
			t.Error(err)
			return
		}
		var names []string
		for rows.Next() {
			var name string
			_ = rows.Scan(&name)
			names = append(names, name)
		}
		rows.Close()
		for _, name := range names {
			if _, err := admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name)); err != nil {
				t.Error(err)
			}
		}
	})
	exists := func(name string) bool {
		var n int
		if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	has := func(name, table string) bool {
		c := openDB(t, "pgx", dbDSN(name))
		defer c.Close()
		return queries(c, "SELECT 1 FROM "+table)
	}
	provision := func(o Options, reset bool) *Result {
		t.Helper()
		res, err := Provision(ctx, o, reset)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// A server left at file_copy_method = copy is asked for no strategy.
	sole, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if clause := fileCopyClause(ctx, sole); clause != "" {
		t.Fatalf("clause on a server that copies = %q", clause)
	}
	sole.Close()

	// Two branches with different migrations get different templates.
	a, b := o, o
	a.Slug, b.Slug = "a", "b"
	b.WorktreeRoot = t.TempDir()
	writeFile(t, b.WorktreeRoot, "database/migrations/001_gadgets.sql", "CREATE TABLE gadgets (id int)")
	shadow := envfile.ShadowName(SanitizeDBName(base, "a"))
	a = withHelper(a, "pgx")
	a.WorktreeEnv = map[string]string{"DB_PORT": port, "SHADOW_DATABASE_URL": dbDSN(shadow)}
	ra, rb := provision(a, false), provision(withHelper(b, "pgx"), false)
	if ra.TemplateDB == rb.TemplateDB || !has(ra.DBName, "widgets") || has(ra.DBName, "gadgets") || !has(rb.DBName, "gadgets") {
		t.Fatalf("branch databases do not follow their own migrations: %+v %+v", ra, rb)
	}
	if !exists(shadow) {
		t.Fatal("the shadow database the worktree names was not created")
	}
	if err := Drop(ctx, a, ra.DBName, ""); err != nil {
		t.Fatal(err)
	}
	if exists(ra.DBName) || exists(shadow) {
		t.Fatal("drop left the clone or its shadow")
	}

	// Without migrate_cmd the clone copies the main database.
	execSQL(t, admin, fmt.Sprintf(`CREATE DATABASE "%s"`, base))
	main := openDB(t, "pgx", dbDSN(base))
	execSQL(t, main, "CREATE TABLE handmade (id int)")
	main.Close()
	copied := o
	copied.Slug, copied.Config.MigrateCmd = "copy", ""
	rc := provision(copied, false)
	if !has(rc.DBName, "handmade") || rc.TemplateDB != "" {
		t.Fatalf("clone did not copy the main database: %+v", rc)
	}
	// With template_source = base the branch's migrations apply to the copy.
	both := o
	both.Slug, both.Config.TemplateSource = "both", "base"
	rd := provision(withHelper(both, "pgx"), false)
	if !has(rd.DBName, "handmade") || !has(rd.DBName, "widgets") || has(base, "widgets") {
		t.Fatal("base copy lacks the migration, or the migration reached the main database")
	}
	empty := o
	empty.Slug, empty.Config.MigrateCmd, empty.Config.TemplateSource = "empty", "", "migrate"
	if re := provision(empty, false); has(re.DBName, "handmade") {
		t.Fatal(`template_source = "migrate" copied the main database`)
	}

	// A session on the main database blocks the copy, is left running, and costs no existing clone.
	app := openDB(t, "pgx", dbDSN(base))
	conn, err := app.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = Provision(ctx, copied, true)
	requireCode(t, err, "PG_BASE_BUSY")
	if err := conn.PingContext(ctx); err != nil {
		t.Fatalf("the app's session was ended: %v", err)
	}
	if !has(rc.DBName, "handmade") {
		t.Fatal("a refused reset dropped the existing clone")
	}

	missing := o
	missing.Slug, missing.Config.TemplateSource = "missing", "base"
	missing.MainEnv = map[string]string{"DB_DATABASE": base + "_absent", "DB_PORT": port, "DB_HOST": "127.0.0.1"}
	_, err = Provision(ctx, missing, false)
	requireCode(t, err, "PG_BASE_MISSING")
}

// Intent: v0.3 plan part 2, gc drops only templates and staging databases carrying base's _av_ marker,
// and nothing in use.
func TestPostgresDerivedListAndDrop(t *testing.T) {
	admin, o := disposablePostgres(t)
	ctx := context.Background()
	base, port := o.MainEnv["DB_DATABASE"], o.MainEnv["DB_PORT"]
	tpl, stg := SanitizeDBName(base, "tpl_0123abcd"), SanitizeDBName(base, "stg_89ef4567")
	// A worktree's clone, a branch named like a template, and another base's template.
	others := []string{SanitizeDBName(base, "feature"), SanitizeDBName(base, "tpl_redesign"), SanitizeDBName(base+"2", "tpl_0123abcd")}
	for _, name := range append([]string{tpl, stg}, others...) {
		execSQL(t, admin, fmt.Sprintf(`CREATE DATABASE "%s"`, name))
		t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name)) })
	}
	found, err := ListDerived(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Derived{{Name: stg}, {Name: tpl, Template: true}}; !slices.Equal(found, want) {
		t.Fatalf("derived = %+v, want %+v", found, want)
	}
	exists := func(name string) bool {
		var n int
		_ = admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n)
		return n == 1
	}
	held := openDB(t, "pgx", fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable", port, tpl))
	conn, err := held.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := DropDerived(ctx, o, tpl, false); err != nil || busy == "" || !exists(tpl) {
		t.Fatalf("a database with a session: busy %q, err %v", busy, err)
	}
	conn.Close()
	held.Close()
	if busy, err := DropDerived(ctx, o, stg, true); err != nil || busy != "" || !exists(stg) {
		t.Fatalf("dry run: busy %q, err %v", busy, err)
	}
	if busy, err := DropDerived(ctx, o, stg, false); err != nil || busy != "" || exists(stg) {
		t.Fatalf("drop: busy %q, err %v", busy, err)
	}
	_, err = DropDerived(ctx, o, base, false)
	requireCode(t, err, "DB_NOT_OWNED")
}

// Intent: v0.3 plan part 2, template_source on MySQL and MariaDB.
func TestMySQLTemplateSource(t *testing.T) {
	conn, o := disposableMySQL(t)
	ctx := context.Background()
	base := o.MainEnv["DB_DATABASE"]
	execSQL(t, conn, "CREATE TABLE "+base+".handmade (id INT)")
	writeFile(t, o.WorktreeRoot, "database/migrations/1.sql", "CREATE TABLE widgets (id INT)")
	cases := []struct {
		source           string
		migrate          bool
		handmade, widget bool
	}{
		{"auto", false, true, false},
		{"auto", true, false, true},
		{"base", true, true, true},
		{"migrate", false, false, false},
	}
	for i, c := range cases {
		wt := o
		wt.Slug, wt.Config.TemplateSource = fmt.Sprintf("case%d", i), c.source
		if c.migrate {
			wt = withHelper(wt, "mysql")
		}
		res, err := Provision(ctx, wt, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := Drop(context.Background(), wt, res.DBName, ""); err != nil {
				t.Error(err)
			}
		})
		has := func(table string) bool { return queries(conn, "SELECT id FROM "+res.DBName+"."+table) }
		if has("handmade") != c.handmade || has("widgets") != c.widget {
			t.Errorf("template_source %s migrate=%v: handmade=%v widgets=%v", c.source, c.migrate, has("handmade"), has("widgets"))
		}
	}
}

// Intent: v0.3 plan part 2, "append STRATEGY = FILE_COPY when file_copy_method = clone" on PostgreSQL 18.
func TestPostgres18FileCopyClone(t *testing.T) {
	admin, o := postgresAt(t, "ARBOVEIL_TEST_POSTGRES_18")
	ctx := context.Background()
	port := o.MainEnv["DB_PORT"]
	// pgx sends an unknown DSN parameter as a session setting, so only these connections clone.
	o.Config.DSN = fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable&file_copy_method=clone", port, o.MainEnv["DB_DATABASE"])
	clone := openDB(t, "pgx", fmt.Sprintf("postgres://postgres@127.0.0.1:%s/postgres?sslmode=disable&file_copy_method=clone", port))
	conn, err := clone.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if clause := fileCopyClause(ctx, conn); clause != " STRATEGY = FILE_COPY" {
		t.Fatalf("clause = %q", clause)
	}
	res, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, name := range []string{res.DBName, res.TemplateDB} {
			if _, err := admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name)); err != nil {
				t.Error(err)
			}
		}
	})
	c := openDB(t, "pgx", fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable", port, res.DBName))
	defer c.Close()
	if !queries(c, "SELECT 1 FROM widgets") {
		t.Fatal("the file-cloned database lacks the template's table")
	}
}
