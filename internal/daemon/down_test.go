package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	_ "modernc.org/sqlite"
)

// Regression for ARBO-15: /worktree/down must return an actionable failure instead of stopped:true when DeleteServices fails.
func TestDownReturnsActionableErrorWhenDeleteServicesFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	home := t.TempDir()
	d, err := Start(Options{HomeDir: home, ProxyPort: port})
	if err != nil {
		t.Fatalf("daemon Start failed: %v", err)
	}
	defer d.Shutdown()

	wtPath := filepath.Join(t.TempDir(), "wt-down-fail")
	wtRec, err := d.store.UpsertWorktree(context.Background(), state.WorktreeRecord{
		WorktreePath: wtPath,
		MainRepoPath: wtPath,
		Project:      "arbo15",
		Slug:         "wt-down-fail",
		Branch:       "feat/down-fail",
		Origin:       fmt.Sprintf("http://wt-down-fail.arbo15.localhost:%d", port),
	})
	if err != nil {
		t.Fatalf("UpsertWorktree failed: %v", err)
	}
	if err := d.store.UpsertService(state.ServiceRecord{
		WorktreePath: wtRec.WorktreePath,
		Name:         "api",
		PID:          4242,
		Port:         18080,
		Route:        "/",
		Origin:       wtRec.Origin,
		Status:       "running",
	}); err != nil {
		t.Fatalf("UpsertService failed: %v", err)
	}

	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)", filepath.ToSlash(d.store.Path()))
	rawDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open state.db: %v", err)
	}
	defer rawDB.Close()

	if _, err := rawDB.Exec(`
		CREATE TRIGGER block_services_delete
		BEFORE DELETE ON services
		BEGIN
			SELECT RAISE(ABORT, 'services delete blocked');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	body, err := json.Marshal(worktreeOnlyReq{WorktreePath: wtRec.WorktreePath})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+d.Meta().ControlAddr+"/worktree/down", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+d.Meta().Token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /worktree/down failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 when DeleteServices fails, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error payload: %v", err)
	}
	if okVal, _ := payload["ok"].(bool); okVal {
		t.Fatalf("expected ok:false, got %+v", payload)
	}
	if _, hasStopped := payload["stopped"]; hasStopped {
		t.Fatalf("expected no stopped field on failure, got %+v", payload)
	}
	if payload["code"] != "STATE_DELETE_SERVICES_FAILED" {
		t.Fatalf("expected code STATE_DELETE_SERVICES_FAILED, got %+v", payload)
	}
	if reason, _ := payload["reason"].(string); !strings.Contains(reason, "services delete blocked") {
		t.Fatalf("expected SQLite failure reason, got %q", reason)
	}
	if fixCmd, _ := payload["fix_command"].(string); strings.TrimSpace(fixCmd) == "" {
		t.Fatalf("expected actionable fix_command, got %+v", payload)
	}

	client, _, err := Connect(home)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	err = client.Down(context.Background(), wtRec.WorktreePath)
	var ae *aperr.Error
	if !errors.As(err, &ae) || ae.Code != "STATE_DELETE_SERVICES_FAILED" || ae.FixCommand == "" {
		t.Fatalf("expected actionable *aperr.Error STATE_DELETE_SERVICES_FAILED, got %v", err)
	}

	remaining, err := d.store.ListServices(wtRec.WorktreePath)
	if err != nil {
		t.Fatalf("ListServices failed: %v", err)
	}
	if len(remaining) != 1 {
		t.Fatalf("expected service row retained after failed DeleteServices, got %d", len(remaining))
	}

	if _, err := rawDB.Exec(`DROP TRIGGER block_services_delete;`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if err := client.Down(context.Background(), wtRec.WorktreePath); err != nil {
		t.Fatalf("retry Down after clearing trigger failed: %v", err)
	}
	remaining, err = d.store.ListServices(wtRec.WorktreePath)
	if err != nil {
		t.Fatalf("ListServices after recovery failed: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected service rows deleted after retry Down, got %d", len(remaining))
	}
}
