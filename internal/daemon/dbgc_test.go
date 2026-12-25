package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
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

	"github.com/niks0501/arboveil/internal/aperr"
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
	if err := d.store.RecordOwned(t.Context(), target, name, oid, d.dbOwner()); err != nil {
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

// Intent (database collection, and skipping what cannot be proved): MySQL gives a database no identity,
// so a stopped daemon's spare is reported and never dropped.
func TestCollectReportsAbandonedMySQLSpares(t *testing.T) {
	d, admin, target := gcFixture(t, "ARBOVEIL_TEST_MYSQL", "mysql", "mysql", func(addr string) string { return "root@tcp(" + addr + ")/" })
	ctx := t.Context()
	dead := db.SanitizeDBName(target.Base, "warm_aaaa")
	mine := db.SanitizeDBName(target.Base, "warm_bbbb")
	gone := db.SanitizeDBName(target.Base, "warm_cccc")
	create(t, admin, "`", dead)
	create(t, admin, "`", mine)
	for name, holder := range map[string]string{dead: "1@earlier", mine: d.dbOwner(), gone: "1@earlier"} {
		if err := d.store.RecordOwned(ctx, target, name, "", holder); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []DBGCRequest{{DryRun: true}, {}} {
		out, err := d.collectDatabases(ctx, q, true)
		if err != nil || len(out.Removed) != 0 || len(out.Skipped) != 1 || out.Skipped[0].Name != dead {
			t.Fatalf("collect %+v = %+v, %v", q, out, err)
		}
		// Only a real pass forgets a spare that is no longer there.
		if _, kept, err := d.store.Owned(ctx, target.Endpoint, target.Base, gone, ""); err != nil || kept != q.DryRun {
			t.Fatalf("record of the absent spare after %+v: %v, %v", q, kept, err)
		}
	}
	var left int
	if err := admin.QueryRow(`SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME IN (?,?)`, dead, mine).Scan(&left); err != nil || left != 2 {
		t.Fatalf("databases left = %d, %v", left, err)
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

// Intent (template collection): a template is pinned to the lease as it is used, and a use is told from
// one a moment earlier.
func TestUsingATemplatePinsItToTheLease(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	if _, err := d.register(t.Context(), wt, &config.Config{Project: "shop"}); err != nil {
		t.Fatal(err)
	}
	ledger := dbLedger{d, state.DBTarget{Endpoint: "127.0.0.1:5432", Base: "shop"}, wt.WorktreePath}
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
	used, _, err := d.store.Owned(t.Context(), ledger.t.Endpoint, ledger.t.Base, "shop_av_tpl_1", "7")
	if err != nil || !used.Equal(at) {
		t.Fatalf("use recorded at %v, want %v (%v)", used, at, err)
	}
	if pins, err := d.store.PinnedTemplates(ledger.t.Endpoint); err != nil || !pins["shop_av_tpl_1"] {
		t.Fatalf("pins = %v, %v", pins, err)
	}
}

// Intent (shadow reuse): a saved environment is handed out again, to a command or a waking preview, only
// while its shadow is still the file arboveil made.
func TestReplacedShadowIsNotReused(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	if err := os.WriteFile(filepath.Join(wt.MainRepoPath, ".env"), []byte("SHADOW_DATABASE_URL=file:./shadow.db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "shop", Env: config.EnvConfig{Files: []string{".env"}}, Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DATABASE_URL"}}
	body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg, CallerEnv: []string{}, HydrateOptions: HydrateOptions{Exec: true}})
	if err != nil {
		t.Fatal(err)
	}
	hydrate := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		d.handleHydrate(w, httptest.NewRequest(http.MethodPost, "/hydrate", bytes.NewReader(body)))
		return w
	}
	if w := hydrate(); w.Code != http.StatusOK {
		t.Fatalf("hydrate: %d %s", w.Code, w.Body)
	}
	s := d.session(wt.WorktreePath)
	saved := s.cached
	if saved == nil {
		t.Fatal("the hydration was not saved for reuse")
	}
	shadow := envfile.ShadowName(saved.Database.DBPath)
	if err := os.Remove(shadow); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shadow, []byte("someone else's"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := httptest.NewRecorder()
	d.handleHydratedEnv(again, httptest.NewRequest(http.MethodPost, "/hydrate/env", bytes.NewReader(body)))
	if again.Code == http.StatusOK || !strings.Contains(again.Body.String(), "SHADOW_DB_NOT_OWNED") {
		t.Fatalf("--no-hydrate reused over a replaced shadow: %d %s", again.Code, again.Body)
	}
	// The --no-hydrate caller must be told the refusal itself, not to hydrate again.
	daemon := httptest.NewServer(http.HandlerFunc(d.handleHydratedEnv))
	defer daemon.Close()
	home := t.TempDir()
	meta, err := json.Marshal(Meta{PID: os.Getpid(), ControlAddr: strings.TrimPrefix(daemon.URL, "http://"), Token: "t", Protocol: protocol})
	if err != nil {
		t.Fatal(err)
	}
	writeEnv(t, MetaPath(home), string(meta))
	if _, err := reuse(t.Context(), home, hydrateRequest{Worktree: wt, Config: cfg, CallerEnv: []string{}}); err == nil || aperr.From(err).Code != "SHADOW_DB_NOT_OWNED" {
		t.Fatalf("--no-hydrate caller: want SHADOW_DB_NOT_OWNED, got %v", err)
	}
	if w := hydrate(); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "SHADOW_DB_NOT_OWNED") {
		t.Fatalf("reused over a replaced shadow: %d %s", w.Code, w.Body)
	}
	p := &preview{d: d, session: s, h: saved}
	s.preview = p
	flight := &wakeFlight{done: make(chan struct{})}
	p.wake(flight)
	var coded *aperr.Error
	if !errors.As(flight.err, &coded) || coded.Code != "SHADOW_DB_NOT_OWNED" {
		t.Fatalf("woke over a replaced shadow: %v", flight.err)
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

// Intent (companion variables): --no-hydrate reuses a saved environment only for a caller whose
// database variables are those it was isolated from.
func TestNoHydrateFollowsCallerDatabaseVars(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("orders")
	writeSeedDB(t, filepath.Join(wt.MainRepoPath, "dev.db"))
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DATABASE_URL"}}
	ask := func(route http.HandlerFunc, caller ...string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg, CallerEnv: caller, HydrateOptions: HydrateOptions{Exec: true}})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		route(w, httptest.NewRequest(http.MethodPost, "/hydrate", bytes.NewReader(body)))
		return w
	}
	if w := ask(d.handleHydrate, "PATH=/bin"); w.Code != http.StatusOK {
		t.Fatalf("hydrate: %d %s", w.Code, w.Body)
	}
	if w := ask(d.handleHydratedEnv, "PATH=/usr/bin"); w.Code != http.StatusOK {
		t.Fatalf("an unrelated variable refused the saved environment: %d %s", w.Code, w.Body)
	}
	if w := ask(d.handleHydratedEnv, "DIRECT_URL=file:./dev.db"); w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "NOT_HYDRATED") {
		t.Fatalf("reused for a caller naming the main database: %d %s", w.Code, w.Body)
	}
}

// Intent (normal shutdown): a spare dropped after the daemon's work is canceled is still proved and
// retired.
func TestSpareCleanupOutlivesShutdownsCancel(t *testing.T) {
	store, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := &Daemon{store: store, masker: redact.NewMasker(), gitContext: ctx}
	ledger := dbLedger{d, state.DBTarget{Endpoint: "tcp:127.0.0.1:3306", Base: "shop"}, t.TempDir()}
	if err := ledger.Created("shop_av_warm", ""); err != nil {
		t.Fatal(err)
	}
	if ours, err := ledger.Owns("shop_av_warm", ""); err != nil || !ours {
		t.Fatalf("owns = %v, %v", ours, err)
	}
	if err := ledger.Forget("shop_av_warm"); err != nil {
		t.Fatal(err)
	}
	if ours, err := ledger.Owns("shop_av_warm", ""); err != nil || ours {
		t.Fatalf("owns after retiring = %v, %v", ours, err)
	}
}

// daemonVar is one of the daemon's own variables that no migration may see.
const daemonVar = "MYSQL_PWD"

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
	// The request below sends no environment, so the daemon's own password must not fill it.
	t.Setenv(daemonVar, t.Name())
	record := "echo \"$DIRECT_URL $" + daemonVar + "\" >direct.txt"
	if runtime.GOOS == "windows" {
		record = "echo %DIRECT_URL% %" + daemonVar + "% > direct.txt"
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
	if err != nil || !strings.HasPrefix(string(seen), "postgres://") || !strings.Contains(string(seen), base+"_av_") || strings.Contains(string(seen), t.Name()) {
		t.Fatalf("the first reset migrated with DIRECT_URL %q, %v", seen, err)
	}

	// A database that only has the name a branch would be given is someone else's: neither reset nor
	// hydrate takes it, and removing the lease they planned leaves it.
	writeEnv("DATABASE_URL=" + url + "\n")
	other := checkout("search")
	planned := db.SanitizeDBName(base, other.Slug)
	create(t, admin, `"`, planned)
	body, err = json.Marshal(hydrateRequest{Worktree: other, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	d.handleReset(w, httptest.NewRequest(http.MethodPost, "/db/reset", bytes.NewReader(body)))
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "DB_NOT_OWNED") {
		t.Fatalf("reset over another's database: %d %s", w.Code, w.Body)
	}
	if _, err := d.provision(t.Context(), other, cfg, "", false, nil); err == nil || !strings.Contains(err.Error(), planned) {
		t.Fatalf("hydrate over another's database: %v", err)
	}
	if written, err := os.ReadFile(filepath.Join(other.WorktreePath, ".env")); !os.IsNotExist(err) {
		t.Fatalf("the refused hydrate wrote an env file: %q, %v", written, err)
	}
	// Cleanup names a database as dropped only when it dropped it.
	left, err := d.removeLease(t.Context(), *mustLease(t, d, other.WorktreePath), false)
	if err != nil || left.DBName != "" {
		t.Fatalf("removal of the refused lease = %+v, %v", left, err)
	}
	var kept int
	if err := admin.QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, planned).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("another's database after removal = %d, %v", kept, err)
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
	own := mustLease(t, d, fresh.WorktreePath)
	if gone, err := d.removeLease(t.Context(), *own, false); err != nil || gone.DBName != own.DBName || gone.DBName == "" {
		t.Fatalf("removal of an owned lease = %+v, %v", gone, err)
	}
	if _, err := admin.Exec(`DROP DATABASE "` + theirs + `"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err != nil {
		t.Fatal(err)
	}

	writeEnv("DATABASE_URL=" + strings.Replace(url, ":"+port+"/", ":1/", 1) + "\n")
	// Nothing listens there, so only the refusal's own words show the lease was checked before connecting.
	if _, err := d.provision(t.Context(), wt, cfg, "", false, nil); err == nil || !strings.Contains(err.Error(), "original database lease") {
		t.Fatalf("hydrate with another server for the lease: %v", err)
	}
	if src, err := d.store.Source(wt.WorktreePath); err != nil || src.Endpoint != addr {
		t.Fatalf("lease server = %q, %v", src.Endpoint, err)
	}
}

// Intent (explicit credentials): a hydrate request that sends no environment is not given the daemon's,
// so migrate_cmd never sees a password the daemon was started with.
func TestHydrateWithoutEnvironmentTakesNoneOfTheDaemons(t *testing.T) {
	d, checkout := hydrationWorktrees(t)
	wt := checkout("billing")
	t.Setenv(daemonVar, t.Name())
	record := "echo \"seen:$" + daemonVar + "\" >seen.txt"
	if runtime.GOOS == "windows" {
		record = "echo seen:%" + daemonVar + "% > seen.txt"
	}
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE", MigrateCmd: record}}
	body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	d.handleHydrate(w, httptest.NewRequest(http.MethodPost, "/hydrate", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("hydrate: %d %s", w.Code, w.Body)
	}
	seen, err := os.ReadFile(filepath.Join(wt.WorktreePath, "seen.txt"))
	if err != nil || !strings.HasPrefix(string(seen), "seen:") || strings.Contains(string(seen), t.Name()) {
		t.Fatalf("migrate_cmd saw %q, %v", seen, err)
	}
}
