package daemon

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newSleepTestPreview(t *testing.T) *preview {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	const server = `require('node:http').createServer((req,res) => {
  res.end(String(process.pid), () => { if (req.url === '/exit') process.exit(0) })
}).listen(Number(process.env.PORT), '127.0.0.1')`
	if err := os.WriteFile(filepath.Join(dir, "server.js"), []byte(server), 0600); err != nil {
		t.Fatal(err)
	}
	wt, err := gitwt.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Start(Options{HomeDir: t.TempDir(), ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	svc := config.ServiceConfig{Cmd: "node server.js", Ready: "http://127.0.0.1:${PORT}/health"}
	cfg := &config.Config{Project: "sleep", Services: map[string]config.ServiceConfig{"api": svc, "web": svc}}
	if _, err := d.register(t.Context(), wt, cfg); err != nil {
		t.Fatal(err)
	}
	s := d.session(wt.WorktreePath)
	if _, _, err := d.start(t.Context(), s, &Hydration{Worktree: wt, Config: cfg}, HydrateOptions{Restart: true}, false); err != nil {
		t.Fatal(err)
	}
	return s.preview
}

func idlePreview(p *preview) {
	p.mu.Lock()
	p.last = time.Now().Add(-2 * p.idle)
	p.mu.Unlock()
	p.sleep()
}

func visitPreview(t *testing.T, p *preview, service, path string, want int) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Host = service + "." + p.h.Worktree.Slug + ".sleep.localhost"
	resp := httptest.NewRecorder()
	p.d.proxySrv.ServeHTTP(resp, req)
	body := resp.Body.String()
	t.Logf("%s%s: HTTP %d %s", service, path, resp.Code, body)
	if resp.Code != want || (want == 503 && !strings.Contains(body, "WAKE_FAILED")) {
		t.Fatalf("want HTTP %d (WAKE_FAILED for 503)", want)
	}
	if want == 200 {
		if _, err := strconv.Atoi(body); err != nil {
			t.Fatalf("expected Node PID: %v", err)
		}
	}
	return body
}

func denySleep(string) error { return errors.New("operation denied") }

// A failed teardown must still retry when no visitor arrives.
func TestSleepFailuresKeepPreviewRunning(t *testing.T) {
	for _, stage := range []string{"stop", "delete"} {
		t.Run(stage, func(t *testing.T) {
			p := newSleepTestPreview(t)
			if stage == "stop" {
				p.stopFn = denySleep
			} else {
				p.deleteFn = denySleep
			}
			idlePreview(p)
			if got := p.State(); got != "running" {
				t.Fatalf("state after failed teardown = %q, want running", got)
			}
			if (p.session.running != [32]byte{}) != (stage == "stop") {
				t.Fatal("only a failed stop should retain the running fingerprint")
			}
			if p.timer == nil || !p.timer.Stop() {
				t.Fatal("idle retry not armed")
			}
			rows, err := p.d.store.ListServices(p.h.Worktree.WorktreePath)
			if err != nil || len(rows) != 2 {
				t.Fatalf("records after failed teardown: %v, %v", rows, err)
			}
			p.stopFn, p.deleteFn = nil, nil
			idlePreview(p)
			if got := p.State(); got != "sleeping" {
				t.Fatalf("state after successful retry = %q, want sleeping", got)
			}
		})
	}
}

// A failed record deletion must not strand visits on the old upstream port.
func TestSleepDeleteFailureRestartsOnVisit(t *testing.T) {
	p := newSleepTestPreview(t)
	before := visitPreview(t, p, "web", "/", 200)
	p.deleteFn = denySleep
	idlePreview(p)
	if after := visitPreview(t, p, "web", "/", 200); before == after {
		t.Fatal("stopped process was not replaced")
	}
}

// Even a preview started with up --restart must check and reuse a healthy stack.
func TestSleepStopFailureReusesLiveServices(t *testing.T) {
	p := newSleepTestPreview(t)
	before := visitPreview(t, p, "web", "/", 200)
	p.stopFn = denySleep
	idlePreview(p)
	// Hold startup at the session lock to observe the shared wake before it finishes.
	p.session.Lock()
	waking := make(chan string, 1)
	go func() {
		defer p.session.Unlock()
		deadline := time.Now().Add(5 * time.Second)
		for p.State() != "waking" && time.Now().Before(deadline) {
			runtime.Gosched()
		}
		waking <- p.State()
	}()
	after := visitPreview(t, p, "web", "/", 200)
	if got := <-waking; got != "waking" || before != after {
		t.Fatalf("state %s, PID %s -> %s; want waking and same process", got, before, after)
	}
}

// A partial stop must block replacement until the surviving service can stop.
func TestSleepPartialStopRetriesOnVisit(t *testing.T) {
	p := newSleepTestPreview(t)
	before := visitPreview(t, p, "web", "/", 200)
	visitPreview(t, p, "api", "/exit", 200)
	key := p.h.Worktree.WorktreePath
	deadline := time.Now().Add(5 * time.Second)
	for p.d.supMgr.ServiceStatuses(key)[0].Status != "exited" {
		if time.Now().After(deadline) {
			t.Fatal("api did not exit")
		}
		runtime.Gosched()
	}
	p.stopFn, p.d.stopWorktree = denySleep, denySleep
	idlePreview(p)
	original := p.d.supMgr.ServiceStatuses(key)
	for range 2 {
		visitPreview(t, p, "web", "/", 503)
		if !slices.Equal(original, p.d.supMgr.ServiceStatuses(key)) {
			t.Fatal("failed stop replaced services")
		}
	}
	p.d.stopWorktree = p.d.supMgr.StopWorktree
	if after := visitPreview(t, p, "web", "/", 200); before == after {
		t.Fatal("partial stack not replaced")
	}
	visitPreview(t, p, "api", "/", 200)
}

// Task intent: a running exec command keeps its worktree's preview from idle
// sleep, and the preview sleeps again once the command's hold ends.
func TestExecHoldKeepsPreviewAwake(t *testing.T) {
	p := newSleepTestPreview(t)
	hold, err := HoldExecIn(t.Context(), p.d.opts.HomeDir, p.h.Worktree.WorktreePath, ExecMail{})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	idlePreview(p)
	if state := p.State(); state != "running" {
		t.Fatalf("held preview is %s", state)
	}
	hold.Release()
	// The daemon drops the hold just after it answers the release.
	for deadline := time.Now().Add(10 * time.Second); p.State() != "sleeping"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("released preview did not sleep")
		}
		idlePreview(p)
	}
}
