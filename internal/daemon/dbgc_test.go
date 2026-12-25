package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
)

func gcFixture(t *testing.T, envName, driver, mode string, dsn func(addr string) string) (*Daemon, *sql.DB, state.DBTarget) {
	t.Helper()
	addr := os.Getenv(envName)
	if addr == "" {
		t.Skip("set " + envName + " to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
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

func ownDatabase(t *testing.T, d *Daemon, admin *sql.DB, target state.DBTarget, name string) {
	t.Helper()
	var oid string
	if err := admin.QueryRow(`SELECT oid::text FROM pg_database WHERE datname = $1`, name).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RecordOwned(t.Context(), target.Endpoint, target.Base, name, oid); err != nil {
		t.Fatal(err)
	}
}

// Intent (database collection): gc --db and the hourly pass remove only unpinned templates and crashed
// staging databases that arboveil recorded creating, and a preview writes nothing.
func TestCollectPostgresDatabases(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_POSTGRES", "pgx", "pg-template", func(addr string) string {
		return "postgres://postgres@" + addr + "/postgres?sslmode=disable"
	})
	ctx := t.Context()
	leased := db.SanitizeDBName(target.Base, "tpl_11111111")
	older := db.SanitizeDBName(target.Base, "tpl_22222222")
	newer := db.SanitizeDBName(target.Base, "tpl_33333333")
	stage := db.SanitizeDBName(target.Base, "stg_44444444")
	// Named like a crashed build, but someone else's.
	lookalike := db.SanitizeDBName(target.Base, "stg_deadbeef")
	for _, name := range []string{leased, older, newer, stage, lookalike} {
		create(t, admin, `"`, name)
	}
	for _, name := range []string{leased, older, newer, stage} {
		ownDatabase(t, d, admin, target, name)
	}
	wt := t.TempDir()
	if _, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{WorktreePath: wt, MainRepoPath: target.MainRepoPath, Project: "shop", Slug: "feat", DBMode: "pg-template", DBName: db.SanitizeDBName(target.Base, "feat")}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PinTemplate(ctx, wt, target.Endpoint, leased); err != nil {
		t.Fatal(err)
	}
	// newer was used after older, both long ago.
	raw, err := sql.Open("sqlite", d.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for name, at := range map[string]int{older: 1000, newer: 2000} {
		if _, err := raw.Exec(`UPDATE db_owned SET last_used=? WHERE name=?`, at, name); err != nil {
			t.Fatal(err)
		}
	}
	collect := func(q DBGCRequest, automatic bool) []string {
		t.Helper()
		out, err := d.collectDatabases(ctx, q, automatic)
		if err != nil || len(out.Skipped) != 1 || out.Skipped[0].Name != lookalike {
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
	// A template just used is inside the hourly pass's grace period.
	recent := db.SanitizeDBName(target.Base, "tpl_55555555")
	create(t, admin, `"`, recent)
	ownDatabase(t, d, admin, target, recent)
	if got := collect(DBGCRequest{}, true); !slices.Equal(got, want(newer)) {
		t.Fatalf("hourly pass = %v", got)
	}
	var left int
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname IN ($1,$2,$3)`, leased, recent, lookalike).Scan(&left); err != nil || left != 3 {
		t.Fatalf("leased, recent and unrecorded databases left = %d, %v", left, err)
	}

	// A drop the server refuses is not reported; one whose record cannot be retired is.
	refused := db.SanitizeDBName(target.Base, "stg_66666666")
	create(t, admin, `"`, refused)
	ownDatabase(t, d, admin, target, refused)
	template := func(is bool) {
		t.Helper()
		if _, err := admin.Exec(fmt.Sprintf(`ALTER DATABASE "%s" IS_TEMPLATE %t`, refused, is)); err != nil {
			t.Fatal(err)
		}
	}
	template(true)
	t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf(`ALTER DATABASE "%s" IS_TEMPLATE false`, refused)) })
	out, err := d.collectDatabases(ctx, DBGCRequest{KeepTemplates: 9}, false)
	if err != nil || len(out.Removed) != 0 || !skippedBase(out, target) {
		t.Fatalf("refused drop: %+v %v", out, err)
	}
	template(false)
	keepRecords(t, raw)
	out, err = d.collectDatabases(ctx, DBGCRequest{KeepTemplates: 9}, false)
	if err != nil || !slices.Equal(out.Removed, []string{refused}) || !skippedBase(out, target) {
		t.Fatalf("record kept: %+v %v", out, err)
	}

	// A target whose settings now name another database is left alone.
	if err := os.WriteFile(filepath.Join(target.MainRepoPath, ".env"), []byte("DB_DATABASE=other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = d.collectDatabases(ctx, DBGCRequest{}, false)
	if err != nil || len(out.Removed) != 0 || len(out.Skipped) != 1 {
		t.Fatalf("changed settings: %+v %v", out, err)
	}
}

// Intent (database collection): only a stopped daemon's spares are abandoned, and one somebody is
// connected to stays.
func TestCollectAbandonedMySQLSpares(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_MYSQL", "mysql", "mysql", func(addr string) string { return "root@tcp(" + addr + ")/" })
	ctx := t.Context()
	dead := db.SanitizeDBName(target.Base, "warm_aaaa")
	mine := db.SanitizeDBName(target.Base, "warm_bbbb")
	unrecorded := db.SanitizeDBName(target.Base, "warm_cccc")
	busy := db.SanitizeDBName(target.Base, "warm_dddd")
	for _, name := range []string{dead, mine, unrecorded, busy} {
		create(t, admin, "`", name)
	}
	for name, owner := range map[string]string{dead: "1@earlier", mine: d.dbOwner(), busy: "1@earlier"} {
		if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, name, owner); err != nil {
			t.Fatal(err)
		}
	}
	// A spare that is gone can leave the shadow arboveil made for it.
	gone := db.SanitizeDBName(target.Base, "warm_eeee")
	shadow := envfile.ShadowName(gone)
	create(t, admin, "`", shadow)
	if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, gone, "1@earlier"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RecordOwned(ctx, target.Endpoint, target.Base, shadow, ""); err != nil {
		t.Fatal(err)
	}
	conn, err := admin.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "USE `"+busy+"`"); err != nil {
		t.Fatal(err)
	}
	want := []string{shadow, dead}
	slices.Sort(want)
	for _, q := range []DBGCRequest{{DryRun: true}, {}} {
		out, err := d.collectDatabases(ctx, q, true)
		slices.Sort(out.Removed)
		if err != nil || !slices.Equal(out.Removed, want) || len(out.Skipped) != 1 || out.Skipped[0].Name != busy {
			t.Fatalf("collect %+v = %+v, %v", q, out, err)
		}
	}
	var left int
	if err := admin.QueryRow(`SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME IN (?,?,?,?)`, dead, mine, unrecorded, busy).Scan(&left); err != nil || left != 3 {
		t.Fatalf("databases left = %d, %v", left, err)
	}

	// A dropped database is listed as removed, never as skipped, whatever fails after its drop.
	stuck := db.SanitizeDBName(target.Base, "warm_gggg")
	stuckShadow := envfile.ShadowName(stuck)
	create(t, admin, "`", stuck)
	create(t, admin, "`", stuckShadow)
	if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, stuck, "1@earlier"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RecordOwned(ctx, target.Endpoint, target.Base, stuckShadow, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec("CREATE TABLE `" + stuckShadow + "`.held (id int) ENGINE=InnoDB"); err != nil {
		t.Fatal(err)
	}
	// Only the collector's connections give up quickly on a lock.
	dsn := "root@tcp(" + strings.TrimPrefix(target.Endpoint, "tcp:") + ")/" + target.Base + "?lock_wait_timeout=1"
	if err := os.WriteFile(filepath.Join(target.MainRepoPath, "arboveil.toml"), []byte("project = \"shop\"\n[database]\nmode = \"mysql\"\nenv_key = \"DB_DATABASE\"\ndsn = \""+dsn+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	explicit := target
	explicit.ExplicitDSN = true
	if err := d.store.TrackDBTarget(ctx, explicit); err != nil {
		t.Fatal(err)
	}
	// An open transaction that has read the table makes the shadow's DROP give up.
	holder, err := admin.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, "SELECT * FROM `"+stuckShadow+"`.held"); err != nil {
		t.Fatal(err)
	}
	skipped := func(out DBGCResult) (names []string) {
		for _, s := range out.Skipped {
			names = append(names, s.Name)
		}
		slices.Sort(names)
		return names
	}
	out, err := d.collectDatabases(ctx, DBGCRequest{}, true)
	held := []string{busy, stuckShadow}
	slices.Sort(held)
	if err != nil || !slices.Equal(out.Removed, []string{stuck}) || !slices.Equal(skipped(out), held) {
		t.Fatalf("shadow drop refused = %+v, %v", out, err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	out, err = d.collectDatabases(ctx, DBGCRequest{}, true)
	if err != nil || !slices.Equal(out.Removed, []string{stuckShadow}) || !slices.Equal(skipped(out), []string{busy}) {
		t.Fatalf("retried = %+v, %v", out, err)
	}

	late := db.SanitizeDBName(target.Base, "warm_ffff")
	lateShadow := envfile.ShadowName(late)
	create(t, admin, "`", late)
	create(t, admin, "`", lateShadow)
	if err := d.store.RecordWarm(ctx, target.Endpoint, target.Base, late, "1@earlier"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.RecordOwned(ctx, target.Endpoint, target.Base, lateShadow, ""); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", d.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	keepRecords(t, raw)
	out, err = d.collectDatabases(ctx, DBGCRequest{}, true)
	want = []string{late, lateShadow}
	slices.Sort(want)
	slices.Sort(out.Removed)
	held = []string{busy, target.Base}
	slices.Sort(held)
	if err != nil || !slices.Equal(out.Removed, want) || !slices.Equal(skipped(out), held) {
		t.Fatalf("record kept = %+v, %v", out, err)
	}
}

func keepRecords(t *testing.T, raw *sql.DB) {
	t.Helper()
	if _, err := raw.Exec(`CREATE TRIGGER keep_owned BEFORE DELETE ON db_owned BEGIN SELECT RAISE(FAIL, 'state is locked'); END`); err != nil {
		t.Fatal(err)
	}
}

func skippedBase(out DBGCResult, target state.DBTarget) bool {
	return slices.ContainsFunc(out.Skipped, func(s DBSkip) bool { return s.Name == target.Base })
}

// Intent (database collection): a leased worktree's template stays through hydrate and db reset, and is
// collected once no lease was made from it.
func TestPostgresLeasedTemplateIsPinned(t *testing.T) {
	addr := os.Getenv("ARBOVEIL_TEST_POSTGRES")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_POSTGRES to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	admin, err := sql.Open("pgx", "postgres://postgres@"+addr+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
	names := func() []string {
		t.Helper()
		rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname LIKE $1 ORDER BY 1`, base+"%")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			out = append(out, name)
		}
		return out
	}
	t.Cleanup(func() {
		for _, name := range names() {
			_, _ = admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
		}
	})
	d, checkout := hydrationWorktrees(t)
	wt, fresh := checkout("orders"), checkout("billing")
	env := fmt.Sprintf("DB_DATABASE=%s\nDB_HOST=%s\nDB_PORT=%s\nDB_USERNAME=postgres\n", base, host, port)
	if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "shop", Env: config.EnvConfig{Files: []string{".env"}}, Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DB_DATABASE", MigrateCmd: "echo migrated"}}
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	built := names()
	if len(built) != 2 {
		t.Fatalf("hydrate left %v, want a clone and a template", built)
	}
	collect := func() []string {
		t.Helper()
		out, err := d.collectDatabases(t.Context(), DBGCRequest{}, false)
		if err != nil || len(out.Skipped) != 0 {
			t.Fatalf("collect: %v %+v", err, out.Skipped)
		}
		return out.Removed
	}
	if got := collect(); len(got) != 0 {
		t.Fatalf("collected a leased template: %v", got)
	}
	body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if got := collect(); len(got) != 0 {
		t.Fatalf("collected the reset lease's template: %v", got)
	}
	// The same slug on another base is not this lease's database.
	if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte(strings.Replace(env, base, base+"x", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	before := names()
	w = httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code == http.StatusOK || !slices.Equal(names(), before) {
		t.Fatalf("reset after the base changed: %d %s, databases %v", w.Code, w.Body, names())
	}
	if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.remove(t.Context(), *mustLease(t, d, wt.WorktreePath), false); err != nil {
		t.Fatal(err)
	}
	// A reset before any hydrate takes the lease that pins its template and lets clean remove its clone.
	body, err = json.Marshal(hydrateRequest{Worktree: fresh, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("reset before hydrate: %d %s", w.Code, w.Body)
	}
	if got := collect(); len(got) != 0 {
		t.Fatalf("collected the template of a lease taken by reset: %v", got)
	}
	if _, err := d.remove(t.Context(), *mustLease(t, d, fresh.WorktreePath), false); err != nil {
		t.Fatal(err)
	}
	if got := collect(); len(got) != 1 || len(names()) != 0 {
		t.Fatalf("after clean: collected %v, left %v", got, names())
	}
}

// Intent (database collection): gc --db removes what its preview lists and no more; an orphaned lease and
// its database stay for the daemon's own lease collection.
func TestDBGCKeepsOrphanedLeases(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup"}}
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}
	lease := mustLease(t, d, wt.WorktreePath)
	runGit(t, wt.MainRepoPath, "worktree", "remove", "--force", wt.WorktreePath)
	for _, body := range []string{`{"dry_run":true}`, `{}`} {
		w := httptest.NewRecorder()
		d.handleDBGC(w, httptest.NewRequest(http.MethodPost, "/db/gc", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("gc %s: %d %s", body, w.Code, w.Body)
		}
		if mustLease(t, d, lease.WorktreePath).DBName != lease.DBName {
			t.Fatalf("gc %s removed an orphaned lease", body)
		}
	}
}

// Intent (companion variables): a process started for a worktree inherits no variable that still names
// the main database, including one no env file holds.
func TestHydrateIsolatesInheritedDatabaseVars(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DATABASE_URL"}}
	h, err := d.provision(t.Context(), wt, cfg, "", false, []string{"DIRECT_URL=file:./dev.db", "DB_DATABASE=dev.db"})
	if err != nil {
		t.Fatal(err)
	}
	clone := h.Database.DBPath
	if h.MergedEnv["DIRECT_URL"] != "file:"+filepath.ToSlash(clone) || h.MergedEnv["DB_DATABASE"] != clone {
		t.Fatalf("inherited variables still name the main database: %q %q, clone %q", h.MergedEnv["DIRECT_URL"], h.MergedEnv["DB_DATABASE"], clone)
	}
}

// Intent (verified targets): settings that no longer derive a lease's database name another base, which
// collection must not adopt.
func TestSyncTargetsSkipsAChangedBase(t *testing.T) {
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	d := &Daemon{store: store, masker: redact.NewMasker()}
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("DB_DATABASE=other\nDB_HOST=127.0.0.1\nDB_PORT=5432\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lease, err := store.UpsertWorktree(t.Context(), state.WorktreeRecord{
		WorktreePath: t.TempDir(), MainRepoPath: repo, Project: "shop", Slug: "feat", DBMode: "pg-template", DBName: db.SanitizeDBName("shop", "feat"),
		Source: &state.CleanupSource{Files: []string{".env"}, Key: "DB_DATABASE", Endpoint: "127.0.0.1:5432"},
	})
	if err != nil {
		t.Fatal(err)
	}
	targets, err := d.syncTargets(t.Context(), []state.WorktreeRecord{lease}, false)
	if err != nil || len(targets) != 0 {
		t.Fatalf("adopted %+v, %v", targets, err)
	}
}

// Intent (template collection): a template is pinned to the lease as it is used, and a use is told from
// one a moment earlier.
func TestUsingATemplatePinsItToTheLease(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	if _, err := d.register(t.Context(), wt, &config.Config{Project: "shop"}); err != nil {
		t.Fatal(err)
	}
	ledger := dbLedger{d, "127.0.0.1:5432", "shop", wt.WorktreePath}
	// Two uses a nanosecond apart, inside one second.
	at := time.Unix(1_800_000_000, 1)
	d.store.Now = func() time.Time { return at }
	if err := ledger.Created("shop_av_tpl_1", "7"); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Nanosecond)
	if err := ledger.Built("shop_av_tpl_1"); err != nil {
		t.Fatal(err)
	}
	used, _, err := d.store.Owned(t.Context(), ledger.endpoint, ledger.base, "shop_av_tpl_1", "7")
	if err != nil || !used.Equal(at) {
		t.Fatalf("use recorded at %v, want %v (%v)", used, at, err)
	}
	if pins, err := d.store.PinnedTemplates(ledger.endpoint); err != nil || !pins["shop_av_tpl_1"] {
		t.Fatalf("pins = %v, %v", pins, err)
	}
}

// Intent (companion variables): a cached hydration is not reused for a caller whose database variables
// differ, or its environment would carry the earlier ones.
func TestCachedHydrationFollowsCallerDatabaseVars(t *testing.T) {
	cfg := &config.Config{Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE"}}
	wt := &gitwt.Info{}
	req := hydrateRequest{Worktree: wt, Config: cfg, CallerEnv: []string{"PATH=/bin"}}
	content := &fileinput.Snapshot{}
	content.Watch(filepath.Join(t.TempDir(), ".env"))
	s := &session{cached: &Hydration{Worktree: wt, Config: cfg}, content: content, callerDB: callerDatabaseEnv(req)}
	req.CallerEnv = []string{"PATH=/usr/bin", "EDITOR=vi"}
	if !s.valid(req) {
		t.Fatal("an unrelated variable discarded the cached hydration")
	}
	for _, added := range []string{"DIRECT_URL=file:./dev.db", "DB_DATABASE=dev.db"} {
		req.CallerEnv = []string{"PATH=/bin", added}
		if s.valid(req) {
			t.Fatalf("reused the cached hydration after %s", added)
		}
	}
}

// Intent (normal shutdown): spares dropped after the daemon's work is canceled still prove their shadow
// and are retired.
func TestSpareCleanupOutlivesShutdownsCancel(t *testing.T) {
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := &Daemon{store: store, masker: redact.NewMasker(), gitContext: ctx}
	o := db.Options{Project: "shop", Config: config.DatabaseConfig{Mode: "mysql", EnvKey: "DB_DATABASE"}, MainEnv: map[string]string{"DB_DATABASE": "shop"}}
	endpoint, err := db.Endpoint(o)
	if err != nil {
		t.Fatal(err)
	}
	ledger := dbLedger{d, endpoint, "shop", t.TempDir()}
	if err := ledger.Created("shop_av__sh_warm", ""); err != nil {
		t.Fatal(err)
	}
	if ours, err := ledger.Owns("shop_av__sh_warm", ""); err != nil || !ours {
		t.Fatalf("owns = %v, %v", ours, err)
	}
	if err := store.RecordWarm(t.Context(), endpoint, "shop", "shop_av_warm", "1@now"); err != nil {
		t.Fatal(err)
	}
	if err := d.retireSpare(o, "shop_av_warm"); err != nil {
		t.Fatal(err)
	}
	if left, err := store.WarmSpares(endpoint, "shop"); err != nil || len(left) != 0 {
		t.Fatalf("spares left = %v, %v", left, err)
	}
}

// Intent (worktree migrations and verified targets): a first reset migrates with the settings hydrate
// would write, hydrate refuses a shadow it did not make before any file names it, and a lease keeps the
// server it was made on.
func TestPostgresFirstResetShadowAndLeaseServer(t *testing.T) {
	addr := os.Getenv("ARBOVEIL_TEST_POSTGRES")
	if addr == "" {
		t.Skip("set ARBOVEIL_TEST_POSTGRES to a disposable loopback server")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected 127.0.0.1:port")
	}
	admin, err := sql.Open("pgx", "postgres://postgres@"+addr+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	var id [8]byte
	rand.Read(id[:])
	base := fmt.Sprintf("shop_%x", id)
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
	d, checkout := hydrationWorktrees(t)
	fresh, wt := checkout("billing"), checkout("orders")
	url := "postgres://postgres@" + addr + "/" + base + "?sslmode=disable"
	writeEnv := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEnv("DATABASE_URL=" + url + "\nDIRECT_URL=" + url + "\n")
	record := `echo "$DIRECT_URL" > direct.txt`
	if runtime.GOOS == "windows" {
		record = `echo %DIRECT_URL%> direct.txt`
	}
	cfg := &config.Config{Project: "shop", Env: config.EnvConfig{Files: []string{".env"}}, Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DATABASE_URL", MigrateCmd: record}}
	body, err := json.Marshal(hydrateRequest{Worktree: fresh, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("first reset: %d %s", w.Code, w.Body)
	}
	seen, err := os.ReadFile(filepath.Join(fresh.WorktreePath, "direct.txt"))
	if err != nil || !strings.HasPrefix(string(seen), "postgres://") || !strings.Contains(string(seen), base+"_av_") {
		t.Fatalf("the first reset migrated with DIRECT_URL %q, %v", seen, err)
	}

	writeEnv("DATABASE_URL=" + url + "\nSHADOW_DATABASE_URL=postgres://postgres@" + addr + "/shadow?sslmode=disable\n")
	theirs := envfile.ShadowName(db.SanitizeDBName(base, wt.Slug))
	create(t, admin, `"`, theirs)
	_, err = d.provision(t.Context(), wt, cfg, "", false, nil)
	if err == nil || !strings.Contains(err.Error(), theirs) {
		t.Fatalf("hydrate over another's shadow database: %v", err)
	}
	if written, err := os.ReadFile(filepath.Join(wt.WorktreePath, ".env")); !os.IsNotExist(err) {
		t.Fatalf("the refused hydrate wrote an env file: %q, %v", written, err)
	}
	if _, err := admin.Exec(`DROP DATABASE "` + theirs + `"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}

	writeEnv("DATABASE_URL=" + strings.Replace(url, ":"+port+"/", ":1/", 1) + "\n")
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err == nil {
		t.Fatal("hydrate accepted another server for the lease")
	}
	if src, err := d.store.Source(wt.WorktreePath); err != nil || src.Endpoint != addr {
		t.Fatalf("lease server = %q, %v", src.Endpoint, err)
	}
}
