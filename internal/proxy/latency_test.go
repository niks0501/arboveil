package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"
)

// Compare the same warmed HTTP exchange with and without a loopback forwarding hop.
func previewRequests(t testing.TB) func(bool) time.Duration {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "preview failed")
	}))
	t.Cleanup(backend.Close)
	proxy := New(0, nil, nil, nil)
	port, e := proxy.Start()
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = proxy.Shutdown(context.Background()) })
	proxy.SetServiceRoute("worktree", "app", "feature", "api", backend.Listener.Addr().(*net.TCPAddr).Port, "/", false)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	return func(forward bool) time.Duration {
		url := backend.URL
		if forward {
			url = fmt.Sprintf("http://127.0.0.1:%d", port)
		}
		req, e := http.NewRequest(http.MethodGet, url+"/preview", nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Host = "feature.app.localhost"
		start := time.Now()
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		body, e := io.ReadAll(resp.Body)
		resp.Body.Close()
		elapsed := time.Since(start)
		if e != nil || resp.StatusCode != 500 || string(body) != "preview failed" {
			t.Fatalf("incorrect preview response: %d %q %v", resp.StatusCode, body, e)
		}
		return elapsed
	}
}

func TestLoopbackOverhead(t *testing.T) {
	send := previewRequests(t)
	send(false)
	send(true)
	var direct, forward []time.Duration
	for range 1000 {
		direct = append(direct, send(false))
		forward = append(forward, send(true))
	}
	slices.Sort(direct)
	slices.Sort(forward)
	delta := forward[989] - direct[989]
	t.Logf("p99 direct %v, routed %v, delta %v", direct[989], forward[989], delta)
	limit := time.Millisecond
	if os.Getenv("ARBOVEIL_LATENCY") == "1" {
		limit = 500 * time.Microsecond
	}
	if delta >= limit {
		t.Errorf("p99 proxy cost %v exceeded budget", delta)
	}
}

func BenchmarkLoopbackProxy(b *testing.B) {
	send := previewRequests(b)
	for b.Loop() {
		send(true)
	}
}
