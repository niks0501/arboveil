package state

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/niks0501/arboveil/internal/gitwt"
)

// Intent (isolation invariant): concurrent hydrates share one WAL store without
// two worktrees getting one Redis database, and a plain update keeps the lease.
func TestStateStoreWALConcurrencyAndUniqueRedisSlots(t *testing.T) {
	home := t.TempDir()
	st, err := Open(home)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	jm, err := st.JournalMode()
	if err != nil || !strings.EqualFold(jm, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q (err=%v)", jm, err)
	}

	const n = 8
	results := make([]WorktreeRecord, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec, uerr := st.UpsertWorktree(context.Background(), WorktreeRecord{
				WorktreePath: fmt.Sprintf("%s/wt-%d", home, idx),
				MainRepoPath: home,
				Project:      "demo",
				Slug:         fmt.Sprintf("wt-%d", idx),
				Branch:       fmt.Sprintf("feat-%d", idx),
				Origin:       fmt.Sprintf("http://wt-%d.demo.localhost:1355", idx),
			}, AllocateRedis(local))
			results[idx] = rec
			errs[idx] = uerr
		}(i)
	}
	wg.Wait()

	seenRedis := map[int]bool{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent UpsertWorktree[%d] failed: %v", i, errs[i])
		}
		rdb := results[i].RedisDB
		if rdb < 1 || rdb > 15 {
			t.Fatalf("expected RedisDB in 1..15 (never 0), got %d", rdb)
		}
		if seenRedis[rdb] {
			t.Fatalf("duplicate RedisDB slot %d assigned across concurrent worktrees", rdb)
		}
		seenRedis[rdb] = true
	}

	// Re-upserting worktree 0 must be 100% idempotent and preserve its RedisDB slot.
	again, err := st.UpsertWorktree(context.Background(), WorktreeRecord{
		WorktreePath: results[0].WorktreePath,
		MainRepoPath: home,
		Project:      "demo",
		Slug:         "wt-0",
		Branch:       "feat-0",
		Origin:       results[0].Origin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.RedisDB != results[0].RedisDB {
		t.Fatalf("idempotent UpsertWorktree changed RedisDB from %d to %d", results[0].RedisDB, again.RedisDB)
	}
}

var local = RedisLease{Isolate: true, Endpoint: "127.0.0.1:6379", Mode: "auto"}

func openStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func hydrate(t *testing.T, st *Store, project string, n int, opts ...UpsertOption) (WorktreeRecord, error) {
	t.Helper()
	return st.UpsertWorktree(context.Background(), WorktreeRecord{
		WorktreePath: fmt.Sprintf("%s/%s/wt-%d", filepath.Dir(st.Path()), project, n),
		MainRepoPath: filepath.Dir(st.Path()) + "/" + project,
		Project:      project,
		Slug:         fmt.Sprintf("wt-%d", n),
		Branch:       fmt.Sprintf("b-%d", n),
		Origin:       fmt.Sprintf("http://wt-%d.%s.localhost:1355", n, project),
	}, opts...)
}

// Intent (isolation invariant): in mode "db" the 16th worktree gets
// REDIS_SLOTS_EXHAUSTED rather than a shared database.
func TestRedisSlotsExhaustedReturnsStructuredError(t *testing.T) {
	st := openStore(t)
	db := local
	db.Mode = "db"
	for i := 1; i <= 15; i++ {
		rec, err := hydrate(t, st, "fullproj", i, AllocateRedis(db))
		if err != nil || rec.RedisDB != i {
			t.Fatalf("worktree %d: database %d (%v)", i, rec.RedisDB, err)
		}
	}
	_, err := hydrate(t, st, "fullproj", 16, AllocateRedis(db))
	if err == nil || !strings.Contains(err.Error(), "REDIS_SLOTS_EXHAUSTED") {
		t.Fatalf("expected REDIS_SLOTS_EXHAUSTED error for 16th worktree, got %v", err)
	}
}

// Intent (20+ parallel worktrees without Redis collisions): 20 worktrees hydrate with Redis off, on auto and on prefix.
func TestTwentyWorktreeScale(t *testing.T) {
	for _, c := range []struct {
		name     string
		lease    RedisLease
		lastDB   int
		lastMode string
	}{
		{name: "redis off", lease: RedisLease{}, lastMode: ""},
		{name: "auto", lease: local, lastMode: "prefix"},
		{name: "prefix", lease: RedisLease{Isolate: true, Endpoint: local.Endpoint, Mode: "prefix"}, lastMode: "prefix"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := openStore(t)
			for n := 1; n <= 20; n++ {
				rec, err := hydrate(t, st, "shop", n, AllocateRedis(c.lease))
				if err != nil {
					t.Fatalf("worktree %d: %v", n, err)
				}
				if rec.WorktreeSlot != n {
					t.Fatalf("worktree %d got slot %d", n, rec.WorktreeSlot)
				}
				if n == 20 && (rec.RedisDB != c.lastDB || rec.RedisMode != c.lastMode) {
					t.Fatalf("worktree 20 leased db %d mode %q", rec.RedisDB, rec.RedisMode)
				}
			}
		})
	}
}

// Intent (20+ parallel worktrees without Redis collisions): databases are scoped to the server across projects, never
// one a main checkout uses, and a freed database and slot are reused.
func TestRedisDatabasesAreScopedByEndpoint(t *testing.T) {
	st := openStore(t)
	other := local
	other.Endpoint = "127.0.0.1:6380"
	reserved := local
	reserved.Reserved = map[int]bool{2: true}
	var first WorktreeRecord
	for _, c := range []struct {
		project string
		lease   RedisLease
		db      int
	}{
		{"shop", local, 1},
		{"blog", local, 2},
		{"shop-b", reserved, 3},
		{"queue", other, 1},
	} {
		rec, err := hydrate(t, st, c.project, 1, AllocateRedis(c.lease))
		if err != nil || rec.RedisDB != c.db {
			t.Fatalf("%s on %s: db %d, want %d (%v)", c.project, c.lease.Endpoint, rec.RedisDB, c.db, err)
		}
		if first.WorktreePath == "" {
			first = rec
		}
	}
	// blog's main checkout starts using database 2, so the lease has to move.
	moved, err := hydrate(t, st, "blog", 1, AllocateRedis(reserved))
	if err != nil || moved.RedisDB != 4 || moved.WorktreeSlot != 2 {
		t.Fatalf("blog after database 2 was reserved: %+v (%v)", moved, err)
	}
	kept, err := hydrate(t, st, "shop", 1)
	if err != nil || kept.RedisDB != 1 || kept.RedisMode != "db" || kept.WorktreeSlot != 1 {
		t.Fatalf("an update without AllocateRedis changed the lease: %+v (%v)", kept, err)
	}
	if err := st.DeleteWorktree(first.WorktreePath); err != nil {
		t.Fatal(err)
	}
	next, err := hydrate(t, st, "new", 1, AllocateRedis(local))
	if err != nil || next.RedisDB != 1 || next.WorktreeSlot != 1 {
		t.Fatalf("freed database and slot not reused: %+v (%v)", next, err)
	}
	off, err := hydrate(t, st, "new", 1, AllocateRedis(RedisLease{}))
	if err != nil || off.RedisDB != 0 || off.RedisMode != "" || off.RedisEndpoint != "" {
		t.Fatalf("turning isolation off kept a lease: %+v (%v)", off, err)
	}
}

// Intent (20+ parallel worktrees without Redis collisions): a state.db written by v0.2.2 gains the columns once, and
// its leases keep their database.
func TestStateColumnsMigrateFromV022(t *testing.T) {
	home := t.TempDir()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(home, "state.db")))
	if err != nil {
		t.Fatal(err)
	}
	wt := gitwt.NormalizePath(filepath.Join(home, "a"))
	// The worktrees table as v0.2.2 created it.
	_, err = db.Exec(`CREATE TABLE worktrees (
		worktree_path TEXT PRIMARY KEY, main_repo_path TEXT NOT NULL, project TEXT NOT NULL,
		slug TEXT NOT NULL, branch TEXT NOT NULL, origin TEXT NOT NULL, inbox_url TEXT NOT NULL DEFAULT '',
		smtp_port INTEGER NOT NULL DEFAULT 0, redis_db INTEGER NOT NULL DEFAULT 1,
		db_mode TEXT NOT NULL DEFAULT 'none', db_name TEXT NOT NULL DEFAULT '', db_path TEXT NOT NULL DEFAULT '',
		golden_path TEXT NOT NULL DEFAULT '', hydrated_at TEXT NOT NULL, updated_at TEXT NOT NULL);
		INSERT INTO worktrees (worktree_path, main_repo_path, project, slug, branch, origin, redis_db, hydrated_at, updated_at)
		VALUES (?, '/m', 'shop', 'a', 'a', 'o', 3, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, wt)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 {
		st, err := Open(home)
		if err != nil {
			t.Fatal(err)
		}
		recs, err := st.ListWorktrees("")
		if err != nil || len(recs) != 1 || recs[0].RedisDB != 3 || recs[0].RedisEndpoint != "" || recs[0].WorktreeSlot != 0 {
			t.Fatalf("migrated records %+v (%v)", recs, err)
		}
		st.Close()
	}
	st, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec, err := st.UpsertWorktree(context.Background(), onlyRecord(t, st), AllocateRedis(local))
	if err != nil || rec.RedisDB != 3 || rec.RedisMode != "db" || rec.RedisEndpoint != local.Endpoint || rec.WorktreeSlot != 1 {
		t.Fatalf("legacy lease after hydrate %+v (%v)", rec, err)
	}
}

func onlyRecord(t *testing.T, st *Store) WorktreeRecord {
	t.Helper()
	recs, err := st.ListWorktrees("")
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %+v (%v)", recs, err)
	}
	return recs[0]
}

// Intent (sibling isolation): two older leases on one number cannot both keep it,
// and the loopback spellings of one port share a pool.
func TestRedisLeasesThatMayShareAServer(t *testing.T) {
	st := openStore(t)
	for i, project := range []string{"shop", "blog"} {
		if _, err := hydrate(t, st, project, 1, AllocateRedis(local)); err != nil {
			t.Fatal(err)
		}
		// What an older version stored: database 1 and no endpoint.
		if _, err := st.db.Exec(`UPDATE worktrees SET redis_db = 1, redis_endpoint = '', redis_mode = '' WHERE project = ?`, project); err != nil {
			t.Fatal(i, err)
		}
	}
	shop, err := hydrate(t, st, "shop", 1, AllocateRedis(local))
	if err != nil || shop.RedisDB != 2 {
		t.Fatalf("shop kept a database blog may hold: %d (%v)", shop.RedisDB, err)
	}
	v6 := local
	v6.Endpoint = "[::1]:6379"
	alias, err := hydrate(t, st, "queue", 1, AllocateRedis(v6))
	if err != nil || alias.RedisDB != 3 {
		t.Fatalf("::1 shares port 6379's databases: %d (%v)", alias.RedisDB, err)
	}
}

// Intent (assign only databases Redis confirms are empty): an older lease's
// number is checked like any other before it is tied to a server.
func TestOldNumberIsBoundOnlyWhenEmpty(t *testing.T) {
	st := openStore(t)
	if _, err := hydrate(t, st, "shop", 1, AllocateRedis(local)); err != nil {
		t.Fatal(err)
	}
	// What an older version stored: database 3 and no endpoint.
	if _, err := st.db.Exec(`UPDATE worktrees SET redis_db = 3, redis_endpoint = '', redis_mode = ''`); err != nil {
		t.Fatal(err)
	}
	filled := local
	filled.Occupied = map[int]bool{3: true}
	rec, err := hydrate(t, st, "shop", 1, AllocateRedis(filled))
	if err != nil || rec.RedisDB != 1 {
		t.Fatalf("database 3 holds keys: %+v (%v)", rec, err)
	}
}
