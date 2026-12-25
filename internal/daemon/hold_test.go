package daemon

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Intent: the running daemon takes on a command before it runs, and lets go of
// it when released.
func TestHoldGuardsAndReleases(t *testing.T) {
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	home := t.TempDir()
	d, e := Start(Options{HomeDir: home, ProxyPort: port})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hold, e := HoldExec(ctx, home)
	if e != nil {
		t.Fatal(e)
	}
	if e := hold.Guard(supervisor.Owned{}); e != nil {
		t.Fatalf("guard: %v", e)
	}
	hold.Release()
	if ctx.Err() != nil {
		t.Fatal("the daemon did not answer the release")
	}
}

// Intent: exec runs nothing it cannot have stopped, as with a daemon left
// running from before the upgrade, which only has the plain hold.
func TestHoldRefusesADaemonThatCannotStopCommands(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/exec/hold", func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	old := httptest.NewServer(mux)
	defer old.Close()
	home := t.TempDir()
	meta := `{"control_addr":"` + strings.TrimPrefix(old.URL, "http://") + `","token":"t"}`
	if e := os.WriteFile(filepath.Join(home, "daemon.json"), []byte(meta), 0o600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hold, e := HoldExec(ctx, home)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Release()
	var refused *aperr.Error
	if e := hold.Guard(supervisor.Owned{}); !errors.As(e, &refused) || refused.Code != "DAEMON_OUTDATED" {
		t.Fatalf("guard: %v, want DAEMON_OUTDATED", e)
	}
}
