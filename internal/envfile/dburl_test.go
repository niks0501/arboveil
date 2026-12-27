package envfile

import (
	"path/filepath"
	"strings"
	"testing"
)

// Intent (SQLite URIs and +driver sub-schemes): a rewrite changes only the database named.
func TestRewriteDatabaseURLSubSchemesAndSQLite(t *testing.T) {
	clone := filepath.Join(t.TempDir(), "feat.sqlite")
	slashed := filepath.ToSlash(clone)
	cases := [][3]string{
		{"postgresql+asyncpg://u:p@127.0.0.1:5432/shop?ssl=disable", "shop_av_x", "postgresql+asyncpg://u:p@127.0.0.1:5432/shop_av_x?ssl=disable"},
		{"mysql+pymysql://u:p@127.0.0.1:3306/shop", "shop_av_x", "mysql+pymysql://u:p@127.0.0.1:3306/shop_av_x"},
		{"file:./dev.db", clone, "file:" + slashed},
		{"file:///old.db", clone, "file:///" + strings.TrimPrefix(slashed, "/")},
		{"postgres://u@127.0.0.1/shop?dbname=shop&sslmode=disable", "shop_av_x", "postgres://u@127.0.0.1/shop_av_x?sslmode=disable"},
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

// Intent (companion variables): none may keep naming the main database, and a shadow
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
	const server = "127.0.0.1:5432"
	got := IsolatedDatabaseVars(env, server, "DATABASE_URL", "pg-template", "shop_av_feat")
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

	// A shadow database is only ever named where it can be created: on the worktree's own server.
	shadow := func(raw, server string) (string, bool) {
		v, ok := IsolatedDatabaseVars(map[string]string{"SHADOW_DATABASE_URL": raw}, server, "DATABASE_URL", "pg-template", "shop_av_feat")["SHADOW_DATABASE_URL"]
		return v, ok
	}
	for _, elsewhere := range []string{
		"postgresql://u:p@db.example.com:5432/shadow",
		"postgresql://u:p@127.0.0.2:5432/shadow",
		"postgresql://u:p@127.0.0.1:5433/shadow",
		"postgresql://u:p@localhost/shadow?host=db.example.com",
		"postgresql://u:p@localhost/shadow?port=5433",
		"postgresql://u:p@localhost/shadow?hostaddr=10.0.0.1",
	} {
		if v, ok := shadow(elsewhere, server); ok {
			t.Errorf("%s on another server was rewritten to %q", elsewhere, v)
		}
	}
	if v, ok := shadow("postgresql://u:p@ignored/shadow?host=DB.internal&dbname=shop", "db.internal:5432"); !ok || v != "postgresql://u:p@ignored/shop_av__sh_feat?host=DB.internal" {
		t.Errorf("shadow named by its query = %q, %v", v, ok)
	}

	// Neither an escaped dbname nor pgx's database may keep naming the main database.
	if v, _ := RewriteDatabaseURL("postgres://u@h/shop?%64bname=shop&database=shop&sslmode=disable", "clone"); v != "postgres://u@h/clone?sslmode=disable" {
		t.Errorf("query override survived: %q", v)
	}
	if v := IsolatedDatabaseVars(map[string]string{"GOOSE_DBSTRING": "host=h database=shop"}, "", "DATABASE_URL", "pg-template", "shop_av_feat")["GOOSE_DBSTRING"]; v != "host=h database=shop_av_feat" {
		t.Errorf("keyword database = %q", v)
	}

	// Goose's spaced keyword form, and a SQLite path with driver options.
	if v := IsolatedDatabaseVars(map[string]string{"GOOSE_DBSTRING": "host=127.0.0.1 dbname = shop"}, "", "DATABASE_URL", "pg-template", "shop_av_feat")["GOOSE_DBSTRING"]; v != "host=127.0.0.1 dbname=shop_av_feat" {
		t.Fatalf("spaced dbname = %q", v)
	}
	if v := IsolatedDatabaseVars(map[string]string{"GOOSE_DBSTRING": "dev.db?_busy_timeout=5000"}, "", "DATABASE_URL", "sqlite-backup", "/wt/clone.db")["GOOSE_DBSTRING"]; v != "/wt/clone.db?_busy_timeout=5000" {
		t.Fatalf("sqlite path with options = %q", v)
	}

	// Another family's variables are not this database's.
	mysql := IsolatedDatabaseVars(map[string]string{"DIRECT_URL": "postgres://u@127.0.0.1/shop", "PGDATABASE": "shop"}, "", "DB_DATABASE", "mysql", "shop_av_feat")
	if len(mysql) != 0 {
		t.Fatalf("mysql mode rewrote PostgreSQL variables: %v", mysql)
	}
}

// Intent: regression - when a valid <=63-char database name has a 54+ char base
// before _av_, ShadowName must stay <=63 chars, distinct, and retain the
// _av__sh_ ownership marker so Drop and GC still recognize it.
func TestShadowNamePreservesMarkerWhenBaseIsLong(t *testing.T) {
	db := "db_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_0_av_wt"
	got := ShadowName(db)
	if got == db {
		t.Fatalf("ShadowName(%q) collided with input", db)
	}
	if len(got) > 63 {
		t.Fatalf("len(ShadowName(%q)) = %d > 63 (%q)", db, len(got), got)
	}
	if !strings.Contains(got, "_av__sh_") {
		t.Fatalf("ShadowName(%q) = %q lost _av__sh_ marker", db, got)
	}
}
