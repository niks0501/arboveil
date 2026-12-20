package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/gitwt"
	"modernc.org/sqlite"
)

// Startup rollback must preserve the same recovery records as an unsuccessful down.
func TestStartRetainsServicesAfterRollbackStopFailure(t *testing.T) {
	home := t.TempDir()
	d, err := Start(Options{HomeDir: home, ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Shutdown()
	ctx := context.Background()
	dir := gitwt.NormalizePath(filepath.Join("..", "..", "testdata", "fixtures", "node-sqlite"))
	wt, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{
		WorktreePath: dir, MainRepoPath: dir, Project: "rollback", Slug: "main", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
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
	svc := config.ServiceConfig{Cmd: "node server.js", Ready: "http://127.0.0.1:${PORT}/health"}
	h := &Hydration{
		Worktree: &gitwt.Info{WorktreePath: dir, Slug: wt.Slug},
		Config:   &config.Config{Project: wt.Project, Services: map[string]config.ServiceConfig{"api": svc, "web": svc}},
	}

	d.masker.Add("private-value")
	denied := errors.New("termination denied: private-value")
	d.stopWorktree = func(string) error { return denied }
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

	client, _, err := Connect(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Down(ctx, dir); err != nil {
		t.Fatal(err)
	}
	rows, err = d.store.ListServices(dir)
	if err != nil {
		t.Fatal(err)
	}
	running = d.supMgr.ServiceStatuses(dir)
	t.Logf("after down retry: %d records, %d supervised services", len(rows), len(running))
	if len(rows) != 0 || len(running) != 0 {
		t.Fatal("down did not finish cleanup")
	}
}
