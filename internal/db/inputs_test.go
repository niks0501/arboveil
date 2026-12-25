package db

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
)

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Intent (template hashing): the listed sources and local scripts of the worktree change the template,
// and nothing else does.
func TestInputHashFollowsWorktreeSchema(t *testing.T) {
	main, wt := t.TempDir(), t.TempDir()
	o := Options{MainRepoRoot: main, WorktreeRoot: wt, Config: config.DatabaseConfig{MigrateCmd: `node scripts/migrate.js && sh scripts/apply "my scripts/run.js" >> migrate.log`, SchemaPaths: []string{"sql"}}}
	hash := func() [32]byte {
		t.Helper()
		h, err := inputHash(o)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	last := hash()
	for _, rel := range []string{
		"database/migrations/1.sql", "migrations/1.sql", "prisma/schema.prisma", "drizzle/0.sql", "alembic/versions/a.py",
		"db/migrate/1.rb", "db/schema.rb", "db/structure.sql", "supabase/migrations/1.sql", "sql/custom.sql", "scripts/migrate.js", "scripts/apply", "my scripts/run.js",
	} {
		writeFile(t, wt, rel, "one")
		if next := hash(); next == last {
			t.Errorf("adding %s did not change the template hash", rel)
		} else {
			last = next
		}
	}
	for _, rel := range []string{"alembic/__pycache__/a.cpython-312.pyc", "prisma/dev.db", "prisma/dev.db-wal", "src/app.js", "migrate.log"} {
		writeFile(t, wt, rel, "noise")
		if hash() != last {
			t.Errorf("%s changed the template hash", rel)
		}
	}
	writeFile(t, main, "database/migrations/2.sql", "main only")
	if hash() != last {
		t.Error("a migration only in the main checkout changed the worktree's hash")
	}
}

// Intent (SQLite URIs): the golden file is found from a URI in the env file.
func TestResolveSQLiteGoldenPathFromURIs(t *testing.T) {
	cases := []struct{ value, file, extra string }{
		{"file:./store.db", "store.db", ""},
		{"sqlite:///var/store.db", "var/store.db", ""},
		{"sqlite+aiosqlite:///./store.db", "store.db", ""},
		{"file:./dev.db", "prisma/dev.db", "prisma/schema.prisma"},
		{"", "prisma/dev.db", ""},
	}
	for _, c := range cases {
		root := t.TempDir()
		writeFile(t, root, c.file, "db")
		if c.extra != "" {
			writeFile(t, root, c.extra, "schema")
		}
		got := resolveSQLiteGoldenPath(Options{MainRepoRoot: root, Config: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DATABASE_URL"}, MainEnv: map[string]string{"DATABASE_URL": c.value}})
		if want := filepath.Join(root, filepath.FromSlash(c.file)); got != want {
			t.Errorf("golden for %q = %q, want %q", c.value, got, want)
		}
	}
}

// Intent (verified targets): the server and database recorded are the ones libpq would reach, which the
// query may name over the URL's own.
func TestPostgresEndpointAndBaseFollowQueryOverrides(t *testing.T) {
	o := Options{Project: "shop", Config: config.DatabaseConfig{Mode: "pg-template", DSN: "postgres://u@127.0.0.1:5432/shop?host=127.0.0.2&port=6000&dbname=other"}}
	endpoint, err := Endpoint(o)
	if err != nil || endpoint != "127.0.0.2:6000" {
		t.Fatalf("endpoint = %q, %v", endpoint, err)
	}
	base, err := BaseName(o)
	if err != nil || base != "other" {
		t.Fatalf("base = %q, %v", base, err)
	}
}
