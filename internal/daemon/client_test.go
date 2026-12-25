package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Verifies non-Up daemon RPC calls with context.Background() enforce a default deadline instead of hanging forever.
func TestClientEnforcesDefaultDeadlineOnHungDaemon(t *testing.T) {
	blockCh := make(chan struct{})
	defer close(blockCh)

	hungSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
	}))
	defer hungSrv.Close()

	addr := strings.TrimPrefix(hungSrv.URL, "http://")
	c := &Client{
		meta:       Meta{ControlAddr: addr, Token: "test-token"},
		http:       &http.Client{Timeout: 0},
		rpcTimeout: 120 * time.Millisecond,
	}

	start := time.Now()
	_, err := c.GC(context.Background())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected timeout error from hung daemon")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected hung RPC to fail promptly near rpcTimeout, took %s", elapsed)
	}
}

// Task intent: --no-hydrate fails closed with NOT_HYDRATED when an older daemon,
// which has no route for it, cannot confirm an earlier hydration.
func TestNoHydrateRefusesAnOlderDaemon(t *testing.T) {
	older := httptest.NewServer(http.NotFoundHandler())
	defer older.Close()
	home := t.TempDir()
	meta, err := json.Marshal(Meta{ControlAddr: strings.TrimPrefix(older.URL, "http://"), Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(MetaPath(home), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Hydrate(context.Background(), home, &gitwt.Info{}, &config.Config{}, "", HydrateOptions{NoHydrate: true})
	if code := aperr.From(err).Code; code != "NOT_HYDRATED" {
		t.Fatalf("got %s: %v", code, err)
	}
}
