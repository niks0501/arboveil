package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Intent (the v0.3 plan's active preview limit): past max_active_previews the
// daemon sleeps the least recently used idle preview, idle_sleep = "0" previews
// stay out of it, and overlapping wakes neither deadlock nor leave more running.

func limitedDaemon(t *testing.T, limit string) *Daemon {
	t.Helper()
	t.Setenv("ARBOVEIL_MAX_ACTIVE_PREVIEWS", limit)
	d, err := Start(Options{HomeDir: t.TempDir(), ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	return d
}

func upPreview(t *testing.T, d *Daemon, name, idleSleep string) *session {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-b", name)
	const server = `require('node:http').createServer((req,res) => res.end(String(process.pid)))
.listen(Number(process.env.PORT), '127.0.0.1')`
	if err := os.WriteFile(filepath.Join(dir, "server.js"), []byte(server), 0600); err != nil {
		t.Fatal(err)
	}
	wt, err := gitwt.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Version: 2, Project: "limit", IdleSleep: idleSleep,
		Env:      config.EnvConfig{DefaultPolicy: "copy-safe"},
		Deps:     config.DepsConfig{Strategy: "none"},
		Database: config.DatabaseConfig{Mode: "none"},
		Services: map[string]config.ServiceConfig{"web": {Cmd: "node server.js", Ready: "http://127.0.0.1:${PORT}/"}},
	}
	hydrateOK(t, d, wt, cfg, 30)
	return d.session(wt.WorktreePath)
}

func hydrateOK(t *testing.T, d *Daemon, wt *gitwt.Info, cfg *config.Config, timeoutSec int) Hydration {
	t.Helper()
	body, err := json.Marshal(hydrateRequest{Worktree: wt, Config: cfg, HydrateOptions: HydrateOptions{TimeoutSec: timeoutSec, Exec: true}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	d.handleHydrate(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hydrate", bytes.NewReader(body)))
	var out Hydration
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("hydrate: %d %s", rec.Code, rec.Body)
	}
	return out
}

func previewState(s *session) string {
	s.Lock()
	defer s.Unlock()
	if s.preview == nil {
		return "none"
	}
	return s.preview.State()
}

func visitStatus(t *testing.T, d *Daemon, s *session) int {
	s.Lock()
	host := s.preview.h.Worktree.Slug + ".limit.localhost"
	s.Unlock()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = host
	resp := httptest.NewRecorder()
	d.proxySrv.ServeHTTP(resp, req)
	return resp.Code
}

// wantStates waits, since a pass that overlapped a start finishes on its own.
func wantStates(t *testing.T, want []string, sessions ...*session) {
	t.Helper()
	var got []string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got = got[:0]
		same := true
		for i, s := range sessions {
			got = append(got, previewState(s))
			same = same && got[i] == want[i]
		}
		if same {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("preview states = %v, want %v", got, want)
		}
	}
}

func TestPreviewLimitSleepsLeastRecentlyUsed(t *testing.T) {
	d := limitedDaemon(t, "2")
	a := upPreview(t, d, "a", "")
	b := upPreview(t, d, "b", "")
	wantStates(t, []string{"running", "running"}, a, b)
	if code := visitStatus(t, d, a); code != 200 {
		t.Fatalf("visit a: %d", code)
	}
	// b is now the least recently used, although a started first.
	c := upPreview(t, d, "c", "")
	wantStates(t, []string{"running", "sleeping", "running"}, a, b, c)
	if code := visitStatus(t, d, b); code != 200 {
		t.Fatalf("visit b: %d", code)
	}
	wantStates(t, []string{"sleeping", "running", "running"}, a, b, c)
}

func TestPreviewLimitNeverStopsABusyPreview(t *testing.T) {
	d := limitedDaemon(t, "1")
	a := upPreview(t, d, "a", "")
	a.Lock()
	p := a.preview
	a.Unlock()
	release, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b := upPreview(t, d, "b", "")
	wantStates(t, []string{"running", "running"}, a, b)
	// The last request leaving a preview applies the limit that had to wait.
	release()
	wantStates(t, []string{"running", "sleeping"}, a, b)
}

// A start's settling pass can run after another preview was used.
func TestPreviewLimitLateSettleKeepsTheLatestUsed(t *testing.T) {
	d := limitedDaemon(t, "1")
	a := upPreview(t, d, "a", "")
	a.Lock()
	p := a.preview
	a.Unlock()
	release, err := p.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b := upPreview(t, d, "b", "")
	wantStates(t, []string{"running", "running"}, a, b)
	// Keep release from queuing its own pass, so only the late one can act.
	d.settling.Lock()
	d.overLimit.Store(false)
	d.settling.Unlock()
	release()
	d.settlePreviews()
	wantStates(t, []string{"running", "sleeping"}, a, b)
}

// A preview used while a pass works is no longer the one to sleep next.
func TestPreviewLimitSettleReordersAfterUse(t *testing.T) {
	d := limitedDaemon(t, "3")
	a := upPreview(t, d, "a", "")
	b := upPreview(t, d, "b", "")
	c := upPreview(t, d, "c", "")
	a.Lock()
	first := a.preview
	a.Unlock()
	b.Lock()
	second := b.preview
	b.Unlock()
	d.settling.Lock()
	d.maxPreviews = 1
	first.stopFn = func(key string) error {
		second.mu.Lock()
		second.touch()
		second.mu.Unlock()
		return d.supMgr.StopWorktree(key)
	}
	d.settling.Unlock()
	d.settlePreviews()
	wantStates(t, []string{"sleeping", "running", "sleeping"}, a, b, c)
}

func TestPreviewLimitLeavesAlwaysOnPreviews(t *testing.T) {
	d := limitedDaemon(t, "1")
	always := upPreview(t, d, "always", "0")
	a := upPreview(t, d, "a", "")
	b := upPreview(t, d, "b", "")
	wantStates(t, []string{"none", "sleeping", "running"}, always, a, b)
	for _, s := range []*session{always, b} {
		s.Lock()
		statuses := d.supMgr.ServiceStatuses(s.cached.Worktree.WorktreePath)
		s.Unlock()
		if len(statuses) != 1 || statuses[0].Status != "running" {
			t.Fatalf("services = %+v, want one running", statuses)
		}
	}
}

func TestPreviewLimitUnderConcurrentWakes(t *testing.T) {
	d := limitedDaemon(t, "1")
	sessions := []*session{upPreview(t, d, "a", ""), upPreview(t, d, "b", ""), upPreview(t, d, "c", "")}
	wantStates(t, []string{"sleeping", "sleeping", "running"}, sessions...)
	for round := range 3 {
		codes := make(chan int, len(sessions))
		for _, s := range sessions {
			go func() { codes <- visitStatus(t, d, s) }()
		}
		for range sessions {
			select {
			case code := <-codes:
				if code != 200 {
					t.Fatalf("round %d: visit answered %d", round, code)
				}
			case <-time.After(60 * time.Second):
				t.Fatal("concurrent wakes did not finish")
			}
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			running := 0
			for _, s := range sessions {
				if previewState(s) == "running" {
					running++
				}
			}
			if running == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: %d previews running, want 1", round, running)
			}
		}
	}
}

// A start that then fails must not erase what a settling pass still owes.
func TestPreviewLimitStartKeepsOwedEviction(t *testing.T) {
	d := limitedDaemon(t, "1")
	d.overLimit.Store(true)
	d.trimPreviews(d.session(t.TempDir()), true)
	if !d.overLimit.Load() {
		t.Fatal("a starting pass cleared the pending eviction")
	}
}

func TestPreviewLimitNeverStopsAPreviewHeldByExec(t *testing.T) {
	d := limitedDaemon(t, "1")
	a := upPreview(t, d, "a", "")
	a.Lock()
	key := a.preview.h.Worktree.WorktreePath
	a.Unlock()
	hold, err := HoldExecIn(t.Context(), d.opts.HomeDir, key, ExecMail{})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	b := upPreview(t, d, "b", "")
	wantStates(t, []string{"running", "running"}, a, b)
	// The command ending applies the limit that had to wait, and counts as a's
	// latest use.
	hold.Release()
	wantStates(t, []string{"running", "sleeping"}, a, b)
}
