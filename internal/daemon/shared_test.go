package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Intent (ARBO-161 part 8, "one shared host stack"): worktrees hydrating together
// run a start_cmd once, in the main checkout, and a stack that answers is never
// started again. A service that cannot start stops setup with its reason.
func TestEnsureSharedStartsOnce(t *testing.T) {
	main := t.TempDir()
	runs := filepath.Join(main, "started.txt")
	// The server is down until the start command has left its file.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(runs); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	cfg := &config.Config{SharedServices: map[string]config.SharedServiceConfig{
		"search": {Ready: server.URL + "/health", StartCmd: "echo up>>started.txt"},
	}}
	d := &Daemon{}
	wt := &gitwt.Info{MainRepoPath: main, WorktreePath: t.TempDir()}

	var started atomic.Int64
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, err := d.ensureShared(t.Context(), wt, cfg, os.Environ(), nil)
			if err != nil {
				t.Error(err)
			} else if status[0].Started {
				started.Add(1)
			}
		}()
	}
	wg.Wait()
	raw, err := os.ReadFile(runs)
	if err != nil || strings.Count(string(raw), "up") != 1 || started.Load() != 1 {
		t.Fatalf("start_cmd ran %q, %d requests report it: %v", raw, started.Load(), err)
	}

	for want, svc := range map[string]config.SharedServiceConfig{
		"has no start_cmd": {Ready: "tcp://127.0.0.1:1"},
		"no such stack":    {Ready: "tcp://127.0.0.1:1", StartCmd: "echo no such stack&& exit 3"},
	} {
		cfg.SharedServices = map[string]config.SharedServiceConfig{"db": svc}
		_, err := d.ensureShared(t.Context(), wt, cfg, os.Environ(), nil)
		if a := aperr.From(err); a == nil || a.Code != "SHARED_SERVICE_NOT_READY" || !strings.Contains(a.Reason, want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}
