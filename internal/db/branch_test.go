package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/redact"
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
					t.Fatalf("%s: %v %s", f, err, os.Getenv("GOOSE_DBSTRING"))
				}
			}
		}
	}
}

type memoryLedger map[string]string

func (l memoryLedger) Created(name, identity string) error { l[name] = identity; return nil }
func (l memoryLedger) Owns(name, identity string) (bool, error) {
	recorded, ok := l[name]
	return ok && recorded == identity, nil
}
func (l memoryLedger) Built(string) error       { return nil }
func (l memoryLedger) Forget(name string) error { delete(l, name); return nil }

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

// Intent (SQLite branches): migrate_cmd runs on the clone in the worktree, bootstrapping a new file when
// there is no golden one, and a failed build leaves nothing to reuse and prints no password.
func TestSQLiteMigrateInWorktree(t *testing.T) {
	ctx := context.Background()
	// '#' and '%' read as syntax in an unescaped file: URI.
	main, wt := filepath.Join(t.TempDir(), "shop#1%"), filepath.Join(t.TempDir(), "feat#2%")
	for _, dir := range []string{main, wt} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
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

	// The marker is made anew, never written through a link left in its place.
	writeFile(t, wt, "notes.txt", "keep")
	if err := os.Link(filepath.Join(wt, "notes.txt"), res.DBPath+sqliteMigrating); err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(ctx, o, true); err != nil {
		t.Fatal(err)
	}
	if kept, err := os.ReadFile(filepath.Join(wt, "notes.txt")); err != nil || string(kept) != "keep" {
		t.Fatalf("the marker was written through a link: %q, %v", kept, err)
	}

	// Without a marker no file is published.
	if err := removeSQLite(res.DBPath); err != nil {
		t.Fatal(err)
	}
	marker := res.DBPath + sqliteMigrating
	if err := os.MkdirAll(filepath.Join(marker, "held"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(ctx, o, false); err == nil {
		t.Fatal("provisioned without its marker")
	}
	if _, err := os.Stat(res.DBPath); !os.IsNotExist(err) {
		t.Fatalf("an unmigrated clone was published: %v", err)
	}
	if err := os.RemoveAll(marker); err != nil {
		t.Fatal(err)
	}

	// A failed migration leaves no half-built file for the next hydrate to reuse, and its error does not
	// repeat the command.
	writeFile(t, wt, "database/migrations/2.sql", "NOT SQL")
	o.CallerEnv = append(o.CallerEnv, "GOOSE_DBSTRING=host=db.internal password=hunter2secret dbname=shop")
	_, err = Provision(ctx, o, true)
	requireCode(t, err, "SQLITE_MIGRATE_FAILED")
	if fix := aperr.From(err).FixCommand; strings.Contains(fix, "TestMigrateHelper") {
		t.Fatalf("fix_command repeats migrate_cmd: %q", fix)
	}
	if strings.Contains(err.Error(), "hunter2secret") || !strings.Contains(err.Error(), "db.internal") {
		t.Fatalf("migration output is not scrubbed of its password alone: %v", err)
	}
	if _, err := os.Stat(res.DBPath); !os.IsNotExist(err) {
		t.Fatalf("half-migrated clone left behind: %v", err)
	}
}

// Intent (a failed reset keeps the good copy): the unfinished marker goes down only once a new copy is
// ready, so a golden file that cannot be copied leaves the old clone to be reused.
func TestSQLiteFailedBackupKeepsTheClone(t *testing.T) {
	ctx := context.Background()
	main, wt := t.TempDir(), t.TempDir()
	o := withHelper(Options{MainRepoRoot: main, WorktreeRoot: wt, Project: "shop", Slug: "feat",
		Config: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE", TemplateSource: "base"}, MainEnv: map[string]string{}}, "sqlite")
	writeFile(t, wt, "database/migrations/1.sql", "CREATE TABLE widgets (id int)")
	golden := openDB(t, "sqlite", filepath.Join(main, "dev.db"))
	execSQL(t, golden, "CREATE TABLE seed (id int)")
	golden.Close()
	res, err := Provision(ctx, o, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(main, "dev.db")); err != nil {
		t.Fatal(err)
	}
	_, err = Provision(ctx, o, true)
	requireCode(t, err, "SQLITE_GOLDEN_MISSING")
	if _, err := os.Stat(res.DBPath + sqliteMigrating); !os.IsNotExist(err) {
		t.Fatalf("the untouched clone is marked unfinished: %v", err)
	}
	if _, err := Provision(ctx, o, false); err != nil {
		t.Fatalf("the clone was not reused: %v", err)
	}
	clone := openDB(t, "sqlite", res.DBPath)
	defer clone.Close()
	if !queries(clone, "SELECT id FROM seed") || !queries(clone, "SELECT id FROM widgets") {
		t.Fatal("the reused clone lost its data")
	}
}

// Intent (guarded resets): migrate_cmd is never given the main checkout's mail, webhook or Redis
// service; a reset that only copies data, and a worktree holding its own lease values, are not held up.
func TestResetEnvRequiresLeaseValues(t *testing.T) {
	const hook = "http://127.0.0.1:1355/_arboveil/inbox/shop/feat/webhook"
	guards := config.GuardConfig{RedisIsolate: true, MailSink: true, WebhookSink: true}
	mail := map[string]string{"MAIL_HOST": "smtp.internal", "MAIL_PORT": "587"}
	webhook := map[string]string{"STRIPE_WEBHOOK_SECRET": "x"}
	redisURL := map[string]string{"REDIS_URL": "redis://127.0.0.1:6379/0"}
	prefix := envfile.RedisPrefix("feat")
	for _, tc := range []struct {
		name           string
		main, worktree map[string]string
		suffix         []string
		copyOnly       bool
		refused        bool
	}{
		{name: "nothing to isolate", main: map[string]string{"APP_NAME": "shop"}},
		{name: "mail", main: mail, worktree: mail, refused: true},
		{name: "another port on the main mail host", main: mail, worktree: map[string]string{"MAIL_HOST": "smtp.internal", "MAIL_PORT": "2501"}, refused: true},
		{name: "leased mail", main: mail, worktree: map[string]string{"MAIL_HOST": "127.0.0.1", "MAIL_PORT": "2501"}},
		{name: "a copy alone", main: mail, worktree: mail, copyOnly: true},
		{name: "webhook", main: webhook, refused: true},
		{name: "another webhook catcher", main: webhook, worktree: map[string]string{"ARBOVEIL_WEBHOOK_URL": "http://127.0.0.1:1355/w"}, refused: true},
		{name: "leased webhook", main: webhook, worktree: map[string]string{"ARBOVEIL_WEBHOOK_URL": hook}},
		{name: "redis", main: map[string]string{"REDIS_HOST": "127.0.0.1"}, refused: true},
		{name: "leased redis database", main: map[string]string{"REDIS_HOST": "127.0.0.1"}, worktree: map[string]string{"REDIS_DB": "3"}},
		{name: "cache prefix alone", main: map[string]string{"REDIS_HOST": "127.0.0.1"}, worktree: map[string]string{"CACHE_PREFIX": prefix}, refused: true},
		{name: "leased database beside a suffixed cache prefix", main: map[string]string{"REDIS_HOST": "127.0.0.1", "CACHE_PREFIX": "shop"}, worktree: map[string]string{"REDIS_DB": "3", "CACHE_PREFIX": "shop_feat"}, suffix: []string{"CACHE_PREFIX"}},
		{name: "suffixed application prefix", main: map[string]string{"REDIS_HOST": "127.0.0.1", "REDIS_PREFIX": "shop"}, worktree: map[string]string{"REDIS_PREFIX": "shop_feat"}, suffix: []string{"REDIS_PREFIX"}},
		{name: "cache prefix over the main Redis URL", main: redisURL, worktree: map[string]string{"REDIS_URL": redisURL["REDIS_URL"], "CACHE_PREFIX": prefix}, refused: true},
		{name: "cache prefix and another database", main: redisURL, worktree: map[string]string{"REDIS_URL": "redis://127.0.0.1:6379/3", "CACHE_PREFIX": prefix}},
		{name: "application prefix", main: redisURL, worktree: map[string]string{"REDIS_URL": redisURL["REDIS_URL"], "REDIS_PREFIX": prefix}},
	} {
		cfg := &config.Config{Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE", MigrateCmd: "exit 0"}, Guard: guards, Env: config.EnvConfig{Suffix: tc.suffix}}
		if tc.copyOnly {
			cfg.Database.MigrateCmd = ""
		}
		// A claimed spare's database is named by its own slug; its lease values are the worktree's.
		o := Options{MainRepoRoot: t.TempDir(), WorktreeRoot: t.TempDir(), Slug: "warm_1", Config: cfg.Database, MainEnv: tc.main, WorktreeEnv: tc.worktree, CallerEnv: []string{}}
		env, err := ResetEnv(o, cfg, "feat", hook, redact.NewMasker())
		if tc.refused {
			var coded *aperr.Error
			if !errors.As(err, &coded) || coded.Code != "DB_RESET_NEEDS_HYDRATE" {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		for key, value := range tc.worktree {
			if env[key] != value {
				t.Errorf("%s: migrations are given %s=%q", tc.name, key, env[key])
			}
		}
	}
}

// Intent (SQLite clones): a database directory linked out of the worktree is refused before anything
// at the far end of the link is removed.
func TestSQLiteLinkedDirectoryIsLeftAlone(t *testing.T) {
	wt, outside := t.TempDir(), t.TempDir()
	o := Options{MainRepoRoot: t.TempDir(), WorktreeRoot: wt, Project: "shop", Slug: "feat", CallerEnv: []string{},
		Config:  config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE", MigrateCmd: "exit 0", TemplateSource: "migrate"},
		MainEnv: map[string]string{}}
	link := filepath.Join(wt, ".arboveil", "db")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir(t, link, outside)
	// Linking the directory's parent leaves the directory itself to be made, behind the link.
	parent := o
	parent.WorktreeRoot = t.TempDir()
	linkDir(t, filepath.Join(parent.WorktreeRoot, ".arboveil"), outside)
	_, err := Provision(context.Background(), parent, false)
	requireCode(t, err, "SQLITE_PATH_REDIRECTED")
	if _, err := os.Stat(filepath.Join(outside, "db")); !os.IsNotExist(err) {
		t.Fatalf("a directory was made outside the worktree: %v", err)
	}
	// The database file itself may be the link.
	file := o
	file.WorktreeRoot = t.TempDir()
	dest := sqliteDestPath(file.WorktreeRoot, file.Slug)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir(t, dest, outside)
	_, err = Provision(context.Background(), file, false)
	requireCode(t, err, "SQLITE_PATH_REDIRECTED")
	// Hydrate asks this before any env file names the path.
	requireCode(t, CheckTarget(context.Background(), file), "SQLITE_PATH_REDIRECTED")

	writeFile(t, outside, "feat.sqlite", "someone else's")
	for _, reset := range []bool{false, true} {
		_, err := Provision(context.Background(), o, reset)
		requireCode(t, err, "SQLITE_PATH_REDIRECTED")
	}
	if body, err := os.ReadFile(filepath.Join(outside, "feat.sqlite")); err != nil || string(body) != "someone else's" {
		t.Fatalf("the file behind the link = %q, %v", body, err)
	}
}

// Intent (PostgreSQL ownership): a database put at a worktree's name while migrate_cmd runs is left as
// it is, whether the reset rebuilds from migrations or from the main database.
func TestPostgresReplacementDuringMigrationIsLeft(t *testing.T) {
	for _, c := range []struct{ name, source, replaced string }{
		{"the clone under a template build", "migrate", ""},
		{"the clone under a base copy", "base", ""},
		// "given" is the staging database migrate_cmd was handed.
		{"the staging database", "base", "given"},
	} {
		t.Run(c.name, func(t *testing.T) {
			admin, o := disposablePostgres(t)
			ctx, base := context.Background(), o.MainEnv["DB_DATABASE"]
			o.Ledger, o.Slug, o.CallerEnv = memoryLedger{}, "feat", []string{}
			o.Config.TemplateSource, o.Config.MigrateCmd = c.source, "exit 0"
			wtDB := SanitizeDBName(base, o.Slug)
			execSQL(t, admin, `CREATE DATABASE "`+base+`"`)
			t.Cleanup(func() {
				rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname LIKE $1`, base+"%")
				if err != nil {
					t.Error(err)
					return
				}
				var names []string
				for rows.Next() {
					var name string
					if err := rows.Scan(&name); err != nil {
						t.Error(err)
					}
					names = append(names, name)
				}
				rows.Close()
				for _, name := range names {
					if _, err := admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`); err != nil {
						t.Error(err)
					}
				}
			})
			if _, err := Provision(ctx, o, false); err != nil {
				t.Fatal(err)
			}
			identity := func() (oid string) {
				t.Helper()
				if err := admin.QueryRow(`SELECT oid::text FROM pg_database WHERE datname = $1`, wtDB).Scan(&oid); err != nil {
					t.Fatal(err)
				}
				return oid
			}
			made := identity()
			// A changed migration makes the reset build again, and the build replaces the clone.
			writeFile(t, o.WorktreeRoot, "database/migrations/2.sql", "two")
			o.Config.MigrateCmd = `"` + os.Args[0] + `" -test.run=TestReplaceDatabaseHelper`
			o.CallerEnv = append(os.Environ(), "ARBOVEIL_HELPER_REPLACE="+cmp.Or(c.replaced, wtDB), "ARBOVEIL_HELPER_PORT="+o.MainEnv["DB_PORT"])
			_, err := Provision(ctx, o, true)
			requireCode(t, err, "DB_NOT_OWNED")
			if c.replaced == "given" {
				if identity() != made {
					t.Fatal("a replaced staging database took the clone's name")
				}
				return
			}
			if identity() == made {
				t.Fatal("the helper did not replace the clone")
			}
			// The next setup finds a database under the clone's name that it did not make.
			_, err = Provision(ctx, o, false)
			requireCode(t, err, "DB_NOT_OWNED")
		})
	}
}

// TestReplaceDatabaseHelper is the migrate_cmd of a reset during which someone else recreates the
// clone.
func TestReplaceDatabaseHelper(t *testing.T) {
	name := os.Getenv("ARBOVEIL_HELPER_REPLACE")
	if name == "" {
		return
	}
	if name == "given" {
		name = os.Getenv("DB_DATABASE")
	}
	admin := openDB(t, "pgx", "postgres://postgres@127.0.0.1:"+os.Getenv("ARBOVEIL_HELPER_PORT")+"/postgres?sslmode=disable")
	execSQL(t, admin, `DROP DATABASE "`+name+`" WITH (FORCE)`)
	execSQL(t, admin, `CREATE DATABASE "`+name+`"`)
}

// Intent (moving migrations): a migration edited while its template is being built is not cached under
// the inputs it was hashed from.
func TestPostgresChangedMigrationsAreNotShared(t *testing.T) {
	admin, o := disposablePostgres(t)
	o.Ledger, o.Slug, o.CallerEnv = memoryLedger{}, "feat", []string{}
	writeFile(t, o.WorktreeRoot, "database/migrations/1.sql", "one")
	o.Config.MigrateCmd = "echo two>>database/migrations/1.sql"
	_, err := Provision(context.Background(), o, false)
	requireCode(t, err, "PG_SCHEMA_CHANGED")
	var left int
	base := o.MainEnv["DB_DATABASE"]
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname LIKE $1`, base+"%").Scan(&left); err != nil || left != 0 {
		t.Fatalf("databases left = %d, %v", left, err)
	}
}

// Intent (branch databases): templates are hashed and migrated per worktree, template_source picks the
// starting data, and only a shadow database arboveil created is used or dropped.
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

	// A database already there under the shadow's name is someone else's.
	execSQL(t, admin, fmt.Sprintf(`CREATE DATABASE "%s"`, shadow))
	_, err = Provision(ctx, a, false)
	requireCode(t, err, "SHADOW_DB_NOT_OWNED")
	if err := Drop(ctx, a, ra.DBName, ""); err != nil {
		t.Fatal(err)
	}
	if !exists(shadow) {
		t.Fatal("drop removed a database arboveil did not create")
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

// lockWatch notes a record retired while another session could take the database's lock.
type lockWatch struct {
	memoryLedger
	t        *testing.T
	admin    *sql.DB
	unlocked *[]string
}

func (l lockWatch) Forget(name string) error {
	conn, err := l.admin.Conn(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	defer conn.Close()
	var free bool
	if err := conn.QueryRowContext(context.Background(), `SELECT pg_try_advisory_lock($1)`, advisoryLockID(name)).Scan(&free); err != nil {
		l.t.Fatal(err)
	}
	if free {
		*l.unlocked = append(*l.unlocked, name)
		if _, err := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, advisoryLockID(name)); err != nil {
			l.t.Fatal(err)
		}
	}
	return l.memoryLedger.Forget(name)
}

// Intent (database collection): only recorded templates and staging databases carrying base's _av_
// marker are dropped, and nothing in use.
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
	if len(found) != 2 || found[0].Name != stg || found[0].Template || found[1].Name != tpl || !found[1].Template {
		t.Fatalf("derived = %+v", found)
	}
	stgFound, tplFound := found[0], found[1]
	ledger, unlocked := o.Ledger.(memoryLedger), []string{}
	o.Ledger = lockWatch{ledger, t, admin, &unlocked}
	unused := func() (bool, error) { return true, nil }
	exists := func(name string) bool {
		var n int
		_ = admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n)
		return n == 1
	}
	if busy, err := DropDerived(ctx, o, stgFound, unused, false); err != nil || busy == "" || !exists(stg) {
		t.Fatalf("a database with no record of creation: busy %q, err %v", busy, err)
	}
	for _, d := range found {
		if err := o.Ledger.Created(d.Name, d.Identity); err != nil {
			t.Fatal(err)
		}
	}
	held := openDB(t, "pgx", fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable", port, tpl))
	conn, err := held.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := DropDerived(ctx, o, tplFound, unused, false); err != nil || busy == "" || !exists(tpl) {
		t.Fatalf("a database with a session: busy %q, err %v", busy, err)
	}
	conn.Close()
	held.Close()
	used := func() (bool, error) { return false, nil }
	if busy, err := DropDerived(ctx, o, tplFound, used, false); err != nil || busy == "" || !exists(tpl) {
		t.Fatalf("a template used since it was listed: busy %q, err %v", busy, err)
	}
	if busy, err := DropDerived(ctx, o, stgFound, unused, true); err != nil || busy != "" || !exists(stg) {
		t.Fatalf("dry run: busy %q, err %v", busy, err)
	}
	if busy, err := DropDerived(ctx, o, stgFound, unused, false); err != nil || busy != "" || exists(stg) {
		t.Fatalf("drop: busy %q, err %v", busy, err)
	}
	if _, kept := ledger[stg]; kept || len(unlocked) != 0 || ledger[tpl] == "" {
		t.Fatalf("records %v, retired without the lock %v", ledger, unlocked)
	}
	_, err = DropDerived(ctx, o, Derived{Name: base}, unused, false)
	requireCode(t, err, "DB_NOT_OWNED")
}

// Intent (branch databases): template_source on MySQL and MariaDB.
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

type statements []string

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	*s = append(*s, data.SQL)
	return ctx
}

func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Intent (PostgreSQL 18): databases are created with STRATEGY = FILE_COPY when file_copy_method = clone.
func TestPostgres18FileCopyClone(t *testing.T) {
	admin, o := postgresAt(t, "ARBOVEIL_TEST_POSTGRES_18")
	ctx := context.Background()
	port := o.MainEnv["DB_PORT"]
	// pgx sends an unknown DSN parameter as a session setting, so only these connections clone.
	o.Config.DSN = fmt.Sprintf("postgres://postgres@127.0.0.1:%s/%s?sslmode=disable&file_copy_method=clone", port, o.MainEnv["DB_DATABASE"])
	cfg, err := pgx.ParseConfig(fmt.Sprintf("postgres://postgres@127.0.0.1:%s/postgres?sslmode=disable&file_copy_method=clone", port))
	if err != nil {
		t.Fatal(err)
	}
	var sent statements
	cfg.Tracer = &sent
	traced := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { traced.Close() })
	conn, err := traced.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	name := o.MainEnv["DB_DATABASE"] + "_av_cloned"
	t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name)) })
	fileCopy := func(q string) bool {
		return strings.HasPrefix(q, "CREATE DATABASE") && strings.Contains(q, "STRATEGY = FILE_COPY")
	}
	// The strategy only applies to a copy, so one is made.
	if err := createDatabase(ctx, conn, name, "template0"); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(sent, fileCopy) {
		t.Fatalf("statements sent: %q", sent)
	}
	// The same server, on a connection left to copy blocks.
	plain := *cfg
	plain.RuntimeParams = map[string]string{"file_copy_method": "copy"}
	var copied statements
	plain.Tracer = &copied
	other := stdlib.OpenDB(plain)
	t.Cleanup(func() { other.Close() })
	copyConn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer copyConn.Close()
	if _, err := admin.Exec(fmt.Sprintf(`DROP DATABASE "%s"`, name)); err != nil {
		t.Fatal(err)
	}
	if err := createDatabase(ctx, copyConn, name, "template0"); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(copied, fileCopy) || !slices.ContainsFunc(copied, func(q string) bool { return strings.HasPrefix(q, "CREATE DATABASE") }) {
		t.Fatalf("statements sent on a copying connection: %q", copied)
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

// Intent (credentials stay out of errors): a password given in a URL's query is removed from a command's
// output, with or without userinfo.
func TestScrubOutputRemovesQueryPasswords(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://db.internal/shop?user=dev&password=s3cret%26pw&sslpassword=k3yphrase"}
	out := scrubOutput(env, "connect s3cret%26pw s3cret&pw k3yphrase at db.internal")
	if strings.Contains(out, "s3cret") || strings.Contains(out, "k3yphrase") || !strings.Contains(out, "at db.internal") {
		t.Fatalf("scrubbed output = %q", out)
	}
}

// Intent (shadow databases): Prisma empties the shadow, so an address that cannot be shown to be the
// worktree's own stops the caller, and the daemon's variables never stand in for the caller's.
func TestShadowIsNamedOnlyWhenVerified(t *testing.T) {
	o := Options{Config: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DATABASE_URL", DSN: "postgres://u@db.internal:6000/shop"}, CallerEnv: []string{}}
	at := func(address string) string { return "postgres://u@" + address }
	named := func() (string, error) { return writtenShadow(o, "shop_av_feat") }
	t.Setenv("SHADOW_DATABASE_URL", at("db.internal:6000/shadow"))
	if got, err := named(); got != "" || err != nil {
		t.Fatalf("shadow from this process's own variable = %q, %v", got, err)
	}
	o.CallerEnv = []string{"SHADOW_DATABASE_URL=" + at("db.internal:6000/shadow")}
	if got, err := named(); got != "shop_av__sh_feat" || err != nil {
		t.Fatalf("shadow from the caller = %q, %v", got, err)
	}
	// An env file wins over the caller, and what it holds is what tools will read.
	for _, address := range []string{"db.internal:5432/shop_av__sh_feat", "db.internal:6000/shop"} {
		o.WorktreeEnv = map[string]string{"SHADOW_DATABASE_URL": at(address)}
		got, err := named()
		var coded *aperr.Error
		if got != "" || !errors.As(err, &coded) || coded.Code != "SHADOW_DB_UNVERIFIED" {
			t.Fatalf("shadow at %s = %q, %v", address, got, err)
		}
	}
	// A build runs with the worktree's files and is given its own shadow in the environment.
	if got, err := shadowFor(o, "shop_av_stg_1"); got != "shop_av__sh_stg_1" || err != nil {
		t.Fatalf("shadow of a build = %q, %v", got, err)
	}
	o.WorktreeEnv = map[string]string{"SHADOW_DATABASE_URL": at("db.internal:6000/shop_av__sh_feat")}
	if got, err := named(); got != "shop_av__sh_feat" || err != nil {
		t.Fatalf("isolated shadow = %q, %v", got, err)
	}
}

// linkDir points link at target. Windows lets any account make a junction, but not a symbolic link.
func linkDir(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// Intent (PostgreSQL ownership): a shadow that could not be recorded is not left behind, since nothing
// would use or remove it.
func TestPostgresUnrecordedShadowIsRemoved(t *testing.T) {
	admin, o := disposablePostgres(t)
	ctx, wtDB := context.Background(), SanitizeDBName(o.MainEnv["DB_DATABASE"], "feat")
	shadow := envfile.ShadowName(wtDB)
	o.Ledger, o.CallerEnv = refusingLedger{memoryLedger{}}, []string{}
	o.WorktreeEnv = map[string]string{"SHADOW_DATABASE_URL": "postgres://postgres@127.0.0.1:" + o.MainEnv["DB_PORT"] + "/" + shadow}
	t.Cleanup(func() {
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS "` + shadow + `"`); err != nil {
			t.Error(err)
		}
	})
	conn, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := ensurePostgresShadow(ctx, conn, o, wtDB); !errors.Is(err, errRefused) {
		t.Fatalf("unrecorded shadow: %v", err)
	}
	var n int
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, shadow).Scan(&n); err != nil || n != 0 {
		t.Fatalf("shadow left = %d, %v", n, err)
	}
}
