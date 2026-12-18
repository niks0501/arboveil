package state

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Source: SCR-626 (SQLite WAL state store, atomic concurrent hydration leases, unique isolated REDIS_DB 1..15).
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
			})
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

// Source: ARBO-4 F11 (16th worktree must fail with REDIS_SLOTS_EXHAUSTED rather than silently sharing Redis DB 15).
func TestRedisSlotsExhaustedReturnsStructuredError(t *testing.T) {
	home := t.TempDir()
	st, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for i := 1; i <= 15; i++ {
		rec, err := st.UpsertWorktree(context.Background(), WorktreeRecord{
			WorktreePath: fmt.Sprintf("%s/wt-%d", home, i),
			MainRepoPath: home,
			Project:      "fullproj",
			Slug:         fmt.Sprintf("wt-%d", i),
			Branch:       fmt.Sprintf("b-%d", i),
			Origin:       fmt.Sprintf("http://wt-%d.fullproj.localhost:1355", i),
		})
		if err != nil {
			t.Fatalf("slot %d failed unexpectedly: %v", i, err)
		}
		if rec.RedisDB != i {
			t.Fatalf("expected slot %d, got %d", i, rec.RedisDB)
		}
	}

	_, err = st.UpsertWorktree(context.Background(), WorktreeRecord{
		WorktreePath: fmt.Sprintf("%s/wt-16", home),
		MainRepoPath: home,
		Project:      "fullproj",
		Slug:         "wt-16",
		Branch:       "b-16",
		Origin:       "http://wt-16.fullproj.localhost:1355",
	})
	if err == nil || !strings.Contains(err.Error(), "REDIS_SLOTS_EXHAUSTED") {
		t.Fatalf("expected REDIS_SLOTS_EXHAUSTED error for 16th worktree, got %v", err)
	}
}
