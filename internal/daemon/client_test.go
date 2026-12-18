package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Source: ARBO-4 F17 (non-Up daemon RPC calls with context.Background() must enforce a default deadline instead of hanging forever).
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
