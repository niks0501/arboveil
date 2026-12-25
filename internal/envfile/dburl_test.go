package envfile

import (
	"path/filepath"
	"testing"
)

// Intent: v0.3 plan part 2, "SQLite URIs" and "+driver sub-schemes": a rewrite changes only the database named.
func TestRewriteDatabaseURLSubSchemesAndSQLite(t *testing.T) {
	clone := filepath.Join(t.TempDir(), "feat.sqlite")
	slashed := filepath.ToSlash(clone)
	cases := [][3]string{
		{"postgresql+asyncpg://u:p@127.0.0.1:5432/shop?ssl=disable", "shop_av_x", "postgresql+asyncpg://u:p@127.0.0.1:5432/shop_av_x?ssl=disable"},
		{"mysql+pymysql://u:p@127.0.0.1:3306/shop", "shop_av_x", "mysql+pymysql://u:p@127.0.0.1:3306/shop_av_x"},
		{"file:./dev.db", clone, "file:" + slashed},
		{"file:./dev.db?connection_limit=1", clone, "file:" + slashed + "?connection_limit=1"},
		{"sqlite:///dev.db", clone, "sqlite:///" + slashed},
		{"sqlite+aiosqlite:///./app.db", clone, "sqlite+aiosqlite:///" + slashed},
	}
	for _, c := range cases {
		if got, ok := RewriteDatabaseURL(c[0], c[1]); !ok || got != c[2] {
			t.Errorf("RewriteDatabaseURL(%q) = %q, %v; want %q", c[0], got, ok, c[2])
		}
	}
	for _, untouched := range []string{"sqlite:///:memory:", "file::memory:?cache=shared", "redis://127.0.0.1:6379/0", "shop"} {
		if got, ok := RewriteDatabaseURL(untouched, clone); ok {
			t.Errorf("RewriteDatabaseURL(%q) rewrote to %q", untouched, got)
		}
	}
}

// Intent: v0.3 plan part 2, companion variables: none may keep naming the main database, and a shadow
// URL never names the worktree's own.
func TestIsolatedDatabaseVars(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":            "postgresql://u:p@localhost:5432/shop?schema=public",
		"DIRECT_URL":              "postgresql://u:p@localhost:5433/shop",
		"SHADOW_DATABASE_URL":     "postgresql://u:p@127.0.0.1:5432/shop_shadow",
		"GOOSE_DBSTRING":          "host=127.0.0.1 user=u dbname=shop sslmode=disable",
		"SQLALCHEMY_DATABASE_URI": "postgresql+psycopg://u:p@localhost/shop",
		"PGDATABASE":              "shop",
	}
	got := IsolatedDatabaseVars(env, "DATABASE_URL", "pg-template", "shop_av_feat")
	want := map[string]string{
		"DIRECT_URL":              "postgresql://u:p@localhost:5433/shop_av_feat",
		"SHADOW_DATABASE_URL":     "postgresql://u:p@127.0.0.1:5432/shop_av__sh_feat",
		"GOOSE_DBSTRING":          "host=127.0.0.1 user=u dbname=shop_av_feat sslmode=disable",
		"SQLALCHEMY_DATABASE_URI": "postgresql+psycopg://u:p@localhost/shop_av_feat",
		"PGDATABASE":              "shop_av_feat",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	// A shadow database on another server cannot be created here, so its URL is left alone.
	env["SHADOW_DATABASE_URL"] = "postgresql://u:p@db.example.com:5432/shadow"
	if v, ok := IsolatedDatabaseVars(env, "DATABASE_URL", "pg-template", "shop_av_feat")["SHADOW_DATABASE_URL"]; ok {
		t.Fatalf("remote shadow URL rewritten to %q", v)
	}

	// Another family's variables are not this database's.
	mysql := IsolatedDatabaseVars(map[string]string{"DIRECT_URL": "postgres://u@127.0.0.1/shop", "PGDATABASE": "shop"}, "DB_DATABASE", "mysql", "shop_av_feat")
	if len(mysql) != 0 {
		t.Fatalf("mysql mode rewrote PostgreSQL variables: %v", mysql)
	}
}
