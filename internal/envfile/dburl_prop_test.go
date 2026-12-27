package envfile

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

// Intent: RewriteDatabaseURL changes only the target database, strips Postgres
// dbname/database query overrides, preserves credentials/host/port/other params,
// and is idempotent.
func TestPropRewriteDatabaseURLTargetOnlyAndIdempotent(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{
			"postgres", "postgresql", "postgresql+psycopg",
			"mysql", "mysql2", "mariadb",
		}).Draw(t, "scheme")
		user := rapid.StringMatching(`[a-z][a-z0-9_]{2,10}`).Draw(t, "user")
		pass := rapid.StringMatching(`[A-Za-z0-9_.-]{4,12}`).Draw(t, "pass")
		host := rapid.SampledFrom([]string{"127.0.0.1", "localhost", "db.internal"}).Draw(t, "host")
		port := rapid.IntRange(1024, 65000).Draw(t, "port")
		oldDB := "main_" + rapid.StringMatching(`[a-z0-9_]{2,12}`).Draw(t, "old_db")
		newDB := "app_av_" + rapid.StringMatching(`[a-z0-9_]{2,16}`).Draw(t, "new_db")

		var params []string
		params = append(params, "sslmode=disable")
		if DatabaseFamily(scheme) == "postgres" {
			overrideKey := rapid.SampledFrom([]string{"dbname", "database", "%64bname"}).Draw(t, "override_key")
			params = append(params, overrideKey+"="+oldDB)
		}
		if rapid.Bool().Draw(t, "extra_param") {
			params = append(params, "connect_timeout=5")
		}

		raw := fmt.Sprintf("%s://%s:%s@%s:%d/%s?%s", scheme, user, pass, host, port, oldDB, strings.Join(params, "&"))
		rewritten, ok := RewriteDatabaseURL(raw, newDB)
		if !ok {
			t.Fatalf("RewriteDatabaseURL(%q, %q) returned ok=false", raw, newDB)
		}

		u, err := url.Parse(rewritten)
		if err != nil {
			t.Fatalf("rewritten URL %q failed to parse: %v", rewritten, err)
		}
		if u.Scheme != scheme {
			t.Fatalf("scheme changed: got %q, want %q", u.Scheme, scheme)
		}
		gotPass, _ := u.User.Password()
		if u.User.Username() != user || gotPass != pass {
			t.Fatalf("credentials changed: got %v, want %s:%s", u.User, user, pass)
		}
		if u.Hostname() != host || u.Port() != strconv.Itoa(port) {
			t.Fatalf("host:port changed: got %s:%s, want %s:%d", u.Hostname(), u.Port(), host, port)
		}
		if u.Path != "/"+newDB {
			t.Fatalf("path = %q, want %q", u.Path, "/"+newDB)
		}
		q := u.Query()
		if q.Get("sslmode") != "disable" {
			t.Fatalf("non-override param sslmode lost in %q", rewritten)
		}
		if DatabaseFamily(scheme) == "postgres" && (q.Has("dbname") || q.Has("database")) {
			t.Fatalf("postgres override param survived in %q", rewritten)
		}

		// Idempotence.
		again, ok2 := RewriteDatabaseURL(rewritten, newDB)
		if !ok2 || again != rewritten {
			t.Fatalf("RewriteDatabaseURL not idempotent: first=%q second=%q ok=%v", rewritten, again, ok2)
		}

		// No-crash + unchanged-on-reject for arbitrary non-URL strings.
		arb := rapid.StringN(0, 120, 120).Draw(t, "arbitrary_dsn")
		out, changed := RewriteDatabaseURL(arb, newDB)
		if !changed && out != arb {
			t.Fatalf("rejected input mutated: in=%q out=%q", arb, out)
		}
	})
}

// Intent: rewriteGoose rewrites Postgres keyword DSNs, MySQL Go DSNs, and
// SQLite paths to target idempotently.
func TestPropRewriteGooseDSNIdempotent(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		oldDB := "orig_" + rapid.StringMatching(`[a-z0-9_]{2,10}`).Draw(t, "old_db")
		newDB := "proj_av_" + rapid.StringMatching(`[a-z0-9_]{2,12}`).Draw(t, "new_db")

		switch rapid.IntRange(0, 1).Draw(t, "dsn_kind") {
		case 0:
			// Postgres libpq keyword/value DSN.
			key := rapid.SampledFrom([]string{"dbname", "database"}).Draw(t, "pg_kw")
			val := oldDB
			if rapid.Bool().Draw(t, "quoted_val") {
				val = "'" + oldDB + "'"
			}
			dsn := fmt.Sprintf("host=127.0.0.1 port=5432 user=app %s=%s sslmode=disable", key, val)
			got, ok := rewriteGoose(dsn, "pg-template", newDB)
			if !ok {
				t.Fatalf("rewriteGoose(%q) returned ok=false", dsn)
			}
			if !strings.Contains(got, key+"="+newDB) || strings.Contains(got, oldDB) {
				t.Fatalf("postgres DSN not isolated: %q", got)
			}
			again, ok2 := rewriteGoose(got, "pg-template", newDB)
			if !ok2 || again != got {
				t.Fatalf("postgres rewriteGoose not idempotent: %q vs %q", got, again)
			}
		default:
			// MySQL go-sql-driver DSN.
			dsn := fmt.Sprintf("root:secret@tcp(127.0.0.1:3306)/%s?parseTime=true", oldDB)
			got, ok := rewriteGoose(dsn, "mysql", newDB)
			if !ok {
				t.Fatalf("rewriteGoose(%q) returned ok=false", dsn)
			}
			if !strings.Contains(got, "/"+newDB+"?") || strings.Contains(got, oldDB) {
				t.Fatalf("mysql DSN not isolated: %q", got)
			}
			again, ok2 := rewriteGoose(got, "mysql", newDB)
			if !ok2 || again != got {
				t.Fatalf("mysql rewriteGoose not idempotent: %q vs %q", got, again)
			}
		}
	})
}

// Intent: RewriteRedisURL strictly rejects databases outside 1..15 and
// non-Redis schemes, rewrites valid URLs (both path and ?db= override) strictly
// into 1..15 while preserving host/port/credentials/other params, and is
// idempotent.
func TestPropRewriteRedisURLBoundsAndIdempotence(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"redis", "rediss", "valkey"}).Draw(t, "scheme")
		host := rapid.SampledFrom([]string{"127.0.0.1", "localhost", "redis.local"}).Draw(t, "host")
		port := rapid.IntRange(1024, 65000).Draw(t, "port")
		oldDB := rapid.IntRange(0, 15).Draw(t, "old_db")

		query := "timeout=5s"
		hasDBQuery := rapid.Bool().Draw(t, "has_db_query")
		if hasDBQuery {
			query += fmt.Sprintf("&db=%d", oldDB)
		}
		raw := fmt.Sprintf("%s://user:pass@%s:%d/%d?%s", scheme, host, port, oldDB, query)

		// Out-of-range DBs must be rejected without modifying the input.
		badDB := rapid.OneOf(rapid.IntRange(-100, 0), rapid.IntRange(16, 1000)).Draw(t, "bad_db")
		if out, ok := RewriteRedisURL(raw, badDB); ok || out != raw {
			t.Fatalf("RewriteRedisURL accepted out-of-range db=%d: ok=%v out=%q", badDB, ok, out)
		}

		// Valid DBs in 1..15 must rewrite path (and ?db= if present) idempotently.
		goodDB := rapid.IntRange(1, 15).Draw(t, "good_db")
		rewritten, ok := RewriteRedisURL(raw, goodDB)
		if !ok {
			t.Fatalf("RewriteRedisURL rejected valid db=%d for %q", goodDB, raw)
		}
		u, err := url.Parse(rewritten)
		if err != nil {
			t.Fatalf("rewritten redis URL %q failed to parse: %v", rewritten, err)
		}
		if u.Path != "/"+strconv.Itoa(goodDB) {
			t.Fatalf("path = %q, want /%d", u.Path, goodDB)
		}
		if hasDBQuery && u.Query().Get("db") != strconv.Itoa(goodDB) {
			t.Fatalf("query db = %q, want %d", u.Query().Get("db"), goodDB)
		}
		if u.Query().Get("timeout") != "5s" || u.Hostname() != host || u.Port() != strconv.Itoa(port) {
			t.Fatalf("redis URL lost host/port/params: %q", rewritten)
		}
		again, ok2 := RewriteRedisURL(rewritten, goodDB)
		if !ok2 || again != rewritten {
			t.Fatalf("RewriteRedisURL not idempotent: %q vs %q", rewritten, again)
		}

		// Non-Redis schemes must be rejected.
		nonRedis := rapid.SampledFrom([]string{"http://127.0.0.1:6379/0", "postgres://127.0.0.1/app", "not a url"}).Draw(t, "non_redis")
		if out, ok := RewriteRedisURL(nonRedis, goodDB); ok || out != nonRedis {
			t.Fatalf("RewriteRedisURL accepted non-redis input %q", nonRedis)
		}
	})
}

// Intent: ShadowName always returns a distinct path for absolute SQLite files
// and a distinct <=63-char name containing _av_ for worktree database
// identifiers.
func TestPropShadowNameDistinctAndBounded(t *testing.T) {
	absRoot, err := filepath.Abs("arboveil-shadow-prop")
	if err != nil {
		t.Fatal(err)
	}
	testprop.Check(t, func(t *rapid.T) {
		base := rapid.StringMatching(`[a-z][a-z0-9_]{0,20}`).Draw(t, "base")
		var slug string
		if rapid.Bool().Draw(t, "long_slug") {
			slug = rapid.StringMatching(`[a-z0-9_]{40,58}`).Draw(t, "slug")
		} else {
			slug = rapid.StringMatching(`[a-z0-9_]{1,20}`).Draw(t, "slug")
		}
		db := base + "_av_" + slug
		if len(db) > 63 {
			db = db[:63]
		}
		sh := ShadowName(db)
		if sh == db {
			t.Fatalf("ShadowName(%q) collided with input", db)
		}
		if len(sh) > 63 {
			t.Fatalf("len(ShadowName(%q)) = %d > 63 (%q)", db, len(sh), sh)
		}
		if !strings.Contains(sh, "_av_") {
			t.Fatalf("ShadowName(%q) = %q lost _av_ marker", db, sh)
		}

		// Absolute SQLite path keeps directory and extension while staying distinct.
		dir := filepath.Join(absRoot, rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(t, "dir"))
		file := filepath.Join(dir, rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(t, "file")+".sqlite")
		shFile := ShadowName(file)
		if shFile == file || filepath.Ext(shFile) != ".sqlite" || filepath.Dir(shFile) != filepath.Dir(file) {
			t.Fatalf("ShadowName(%q) = %q broke path invariant", file, shFile)
		}
	})
}
