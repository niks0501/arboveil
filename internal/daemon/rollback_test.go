package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/gitwt"
	"modernc.org/sqlite"
)

func newRollbackStack(t *testing.T) (*Daemon, *Hydration, string) {
	t.Helper()
	home := t.TempDir()
	d, err := Start(Options{HomeDir: home, ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Shutdown() })
	ctx := context.Background()
	dir := gitwt.NormalizePath(filepath.Join("..", "..", "testdata", "fixtures", "node-sqlite"))
	wt, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{
		WorktreePath: dir, MainRepoPath: dir, Project: "rollback", Slug: "main", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := config.ServiceConfig{Cmd: "node server.js", Ready: "http://127.0.0.1:${PORT}/health"}
	h := &Hydration{
		Worktree: &gitwt.Info{WorktreePath: dir, Slug: wt.Slug},
		Config:   &config.Config{Project: wt.Project, Services: map[string]config.ServiceConfig{"api": svc, "web": svc}},
	}

	return d, h, home
}

func TestStartRetainsServicesAfterReplacementStopFailure(t *testing.T) {
	d, h, home := newRollbackStack(t)
	ctx := context.Background()
	dir := h.Worktree.WorktreePath
	session := d.session(dir)
	original, _, err := d.start(ctx, session, h, HydrateOptions{}, false)
	if err != nil {
		t.Fatal(err)
	}
	records := func() []state.ServiceRecord {
		t.Helper()
		rows, err := d.store.ListServices(dir)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := records()
	if len(before) != 2 || len(original) != 2 {
		t.Fatal("expected two registered services")
	}
	denied := errors.New("termination denied")
	d.stopWorktree = func(string) error { return denied }
	for _, restart := range []bool{true, false} {
		_, _, err = d.start(ctx, session, h, HydrateOptions{Restart: restart}, false)
		rows, running := records(), d.supMgr.ServiceStatuses(dir)
		unchanged := slices.Equal(rows, before) && slices.Equal(running, original)
		t.Logf("restart=%v: %v; %d records, %d supervised services, unchanged=%v", restart, err, len(rows), len(running), unchanged)
		if !errors.Is(err, denied) || !unchanged {
			t.Fatal("failed replacement must retain the original records and services")
		}
	}
	d.stopWorktree = d.supMgr.StopWorktree
	verifyDownRetry(t, d, home, dir)
}

// Startup rollback must preserve the same recovery records as an unsuccessful down.
func TestStartRetainsServicesAfterRollbackStopFailure(t *testing.T) {
	d, h, home := newRollbackStack(t)
	ctx := context.Background()
	dir := h.Worktree.WorktreePath
	db, err := sql.Open("sqlite", d.store.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_second BEFORE INSERT ON services
		WHEN EXISTS (SELECT 1 FROM services)
		BEGIN SELECT RAISE(ABORT, 'registration blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	d.masker.Add("private-value")
	denied := errors.New("termination denied: private-value")
	d.stopWorktree = func(key string) error {
		if len(d.supMgr.ServiceStatuses(key)) == 0 {
			return nil
		}
		return denied
	}
	_, _, err = d.start(ctx, d.session(dir), h, HydrateOptions{}, false)
	d.stopWorktree = d.supMgr.StopWorktree
	var writeErr *sqlite.Error
	if !errors.As(err, &writeErr) || !strings.Contains(writeErr.Error(), "registration blocked") {
		t.Fatalf("missing registration error: %v", err)
	}

	response := httptest.NewRecorder()
	d.failure(response, err)
	var failure aperr.Error
	if e := json.Unmarshal(response.Body.Bytes(), &failure); e != nil {
		t.Fatal(e)
	}
	t.Logf("startup response: %s", response.Body)
	if !errors.Is(err, denied) || failure.Details["stage"] != "stop_worktree" ||
		!strings.Contains(failure.Reason, "registration blocked") || !strings.Contains(failure.Reason, "termination denied") ||
		strings.Contains(response.Body.String(), "private-value") || !strings.Contains(failure.FixCommand, "arboveil down") {
		t.Error("expected both failures, masked stop details and down guidance")
	}

	rows, err := d.store.ListServices(dir)
	if err != nil {
		t.Fatal(err)
	}
	running := d.supMgr.ServiceStatuses(dir)
	t.Logf("after failed stop: %d records, %d supervised services", len(rows), len(running))
	if len(rows) != 1 || len(running) != 2 || rows[0].PID != running[0].PID || rows[0].Name != running[0].Name {
		t.Fatal("first registration did not survive failed stop")
	}

	verifyDownRetry(t, d, home, dir)
}

func verifyDownRetry(t *testing.T, d *Daemon, home, dir string) {
	t.Helper()
	client, _, err := Connect(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Down(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	rows, err := d.store.ListServices(dir)
	if err != nil {
		t.Fatal(err)
	}
	running := d.supMgr.ServiceStatuses(dir)
	t.Logf("after down retry: %d records, %d supervised services", len(rows), len(running))
	if len(rows) != 0 || len(running) != 0 {
		t.Fatal("down did not finish cleanup")
	}
}
