package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/supervisor"
)

type manifest struct {
	Reused    bool                       `json:"reused"`
	Services  []supervisor.ServiceStatus `json:"services"`
	Profile   string                     `json:"browser_profile_dir"`
	Count     int                        `json:"count"`
	SMTP      int                        `json:"smtp_port"`
	Worktrees []struct {
		Branch  string    `json:"branch"`
		Checked time.Time `json:"git_checked_at"`
		Dirty   bool      `json:"dirty"`
	} `json:"worktrees"`
}
type stack struct {
	home, root, wt string
	port           int
	server         *daemon.Daemon
}

func (s *stack) run(t testing.TB, args ...string) manifest {
	t.Helper()
	r := cli.NewRunner()
	r.Cwd = s.wt
	r.HomeDir = s.home
	var out bytes.Buffer
	r.Stdout = &out
	code := r.Run(append(args, "--json"))
	var m manifest
	if code != 0 || json.Unmarshal(out.Bytes(), &m) != nil {
		t.Fatalf("%v: exit %d: %s", args, code, out.String())
	}
	return m
}

func (s *stack) start(t testing.TB) {
	t.Helper()
	d, e := daemon.Start(daemon.Options{HomeDir: s.home, ProxyPort: s.port})
	if e != nil {
		t.Fatal(e)
	}
	s.server = d
}

func prepareStack(t testing.TB) *stack {
	t.Helper()
	if _, e := exec.LookPath("node"); e != nil {
		t.Skip("Node required for service probes")
	}
	s := &stack{home: t.TempDir(), root: t.TempDir(), port: pickFreePort(t)}
	parent := t.TempDir()
	runGitClean(t, s.root, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(s.root, "arboveil.toml"), `version=2
project="latency"
[env]
files=[".env"]
[services.api]
cmd="node server.js"
route="/"
ready="tcp://127.0.0.1:${PORT}"
[deps]
strategy="hash-pool"
paths=["node_modules"]
lockfiles=["package-lock.json"]
[guard]
mail_sink=true
`)
	mustWriteFile(t, filepath.Join(s.root, "server.js"), `require('http').createServer((req,res)=>res.end('ready')).listen(Number(process.env.PORT),'127.0.0.1')`)
	mustWriteFile(t, filepath.Join(s.root, ".env"), "APP_NAME=latency\n")
	mustWriteFile(t, filepath.Join(s.root, "package-lock.json"), `{"name":"latency","lockfileVersion":3}`)
	mustWriteFile(t, filepath.Join(s.root, "node_modules", "example", "index.js"), `module.exports = 'example'`)
	runGitClean(t, s.root, "add", "server.js", "arboveil.toml", "package-lock.json")
	runGitClean(t, s.root, "commit", "-m", "preview")
	s.start(t)
	t.Cleanup(func() { s.server.Shutdown() })
	t.Cleanup(func() {
		if _, err := daemon.ReadMeta(s.home); err != nil {
			return
		}
		for i := range 5 {
			s.wt = filepath.Join(parent, fmt.Sprint(i))
			s.run(t, "clean")
		}
		s.run(t, "gc", "--deps")
	})
	for i := range 5 {
		s.wt = filepath.Join(parent, fmt.Sprint(i))
		runGitClean(t, s.root, "worktree", "add", "-b", fmt.Sprintf("feature/%d", i), s.wt)
		s.run(t, "hydrate")
	}
	return s
}

// The agent contract requires a single JSON document and stable service identity until an explicit restart.
func TestWarmCommands(t *testing.T) {
	s := prepareStack(t)
	first := s.run(t, "up")
	if len(first.Services) != 1 || first.Profile == "" {
		t.Fatal(first)
	}
	pid := first.Services[0].PID
	if st := s.run(t, "status"); len(st.Services) != 1 || st.Services[0].PID != pid || st.Profile != first.Profile {
		t.Fatalf("status mismatch: %+v", st)
	}
	if other, e := daemon.Start(daemon.Options{HomeDir: s.home, ProxyPort: pickFreePort(t)}); e == nil {
		other.Shutdown()
		t.Fatal("a second daemon took ownership")
	}
	s.run(t, "gc", "--deps")
	if _, e := os.Stat(filepath.Join(s.wt, "node_modules", "example", "index.js")); e != nil {
		t.Fatalf("active pool evicted: %v", e)
	}
	if m := s.run(t, "ls"); m.Count != 5 {
		t.Fatal(m)
	}
	for _, tc := range []struct {
		name  string
		limit time.Duration
	}{{"detect", 500 * time.Microsecond}, {"hydrate", 12 * time.Millisecond}, {"up", 15 * time.Millisecond}, {"ls", 40 * time.Millisecond}} {
		var samples []time.Duration
		for range 15 {
			batch := time.Duration(1)
			start := time.Now()
			if tc.name == "detect" {
				// Batch sub-millisecond samples to exceed the Windows timer resolution.
				batch = 32
				for range batch {
					wt, e := gitwt.Detect(s.wt)
					if e != nil || wt.Branch != "feature/4" || wt.IsMain {
						t.Fatalf("%+v: %v", wt, e)
					}
				}
			} else {
				m := s.run(t, tc.name)
				if tc.name == "up" && (len(m.Services) != 1 || m.Services[0].PID != pid || !m.Reused) {
					t.Fatalf("did not reuse %d: %+v", pid, m)
				}
			}
			samples = append(samples, time.Since(start)/batch)
		}
		slices.Sort(samples)
		median := samples[len(samples)/2]
		t.Logf("%s median %v", tc.name, median)
		if os.Getenv("ARBOVEIL_LATENCY") != "1" {
			tc.limit = map[string]time.Duration{"detect": 2, "hydrate": 25, "up": 25, "ls": 50}[tc.name] * time.Millisecond
		}
		if median >= tc.limit {
			t.Errorf("%s exceeded %v", tc.name, tc.limit)
		}
	}
	if m := s.run(t, "up", "--restart"); len(m.Services) != 1 || m.Services[0].PID == pid || m.Reused {
		t.Fatalf("restart did not replace %d", pid)
	}
	mustWriteFile(t, filepath.Join(s.root, ".env"), "APP_NAME=edited-latency\n")
	s.run(t, "hydrate")
	if b, e := os.ReadFile(filepath.Join(s.wt, ".env")); e != nil || !bytes.Contains(b, []byte("edited-latency")) {
		t.Fatalf("stale env: %v", e)
	}
	runGitClean(t, s.wt, "switch", "--detach")
	wt, e := gitwt.Detect(s.wt)
	if e != nil || wt.Branch != "HEAD" || wt.IsMain {
		t.Fatalf("stale worktree: %+v %v", wt, e)
	}
	runGitClean(t, s.wt, "switch", "feature/4")
	s.server.Shutdown()
	s.start(t)
	if m := s.run(t, "status"); m.SMTP != first.SMTP || m.SMTP <= 0 {
		t.Fatalf("SMTP changed: %d to %d", first.SMTP, m.SMTP)
	}
	s.server.Shutdown()
	occupied, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", first.SMTP))
	if e != nil {
		t.Fatal(e)
	}
	defer occupied.Close()
	s.start(t)
	// Boot binds no mail listener, so the taken port is replaced on the next use.
	s.run(t, "hydrate")
	if m := s.run(t, "status"); m.SMTP <= 0 || m.SMTP == first.SMTP {
		t.Fatalf("expected replacement SMTP port, got %d", m.SMTP)
	}
}

// Phase 2 list returns the last Git flags immediately, even after they expire; --refresh waits for new flags.
// Background Git checks start only after the response and never run more than one Git process at a time.
func TestListExpiredGitSnapshot(t *testing.T) {
	s := prepareStack(t)
	runGitClean(t, s.root, "config", "status.showUntrackedFiles", "no")
	want := func(m manifest) (time.Time, bool) {
		t.Helper()
		if m.Count != 5 {
			t.Fatalf("expected five worktrees, got %d", m.Count)
		}
		for _, wt := range m.Worktrees {
			if wt.Branch == "feature/4" {
				return wt.Checked, wt.Dirty
			}
		}
		t.Fatal("feature/4 missing")
		return time.Time{}, false
	}
	before, dirty := want(s.run(t, "ls", "--refresh"))
	if before.IsZero() || dirty {
		t.Fatalf("expected a timestamp for the clean checkout: %v dirty %v", before, dirty)
	}
	server := filepath.Join(s.wt, "server.js")
	original, err := os.ReadFile(server)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, server, "// edited after explicit refresh\n")
	// Pass the production TTL instead of changing the clock or mocking Git.
	<-time.After(time.Until(before.Add(1100 * time.Millisecond)))
	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	start := time.Now()
	cached, _ := want(s.run(t, "ls"))
	elapsed := time.Since(start)
	if !cached.Equal(before) {
		t.Fatalf("expired list waited for a new Git check: got %v, want %v", cached, before)
	}
	limit := 50 * time.Millisecond
	if os.Getenv("ARBOVEIL_LATENCY") == "1" {
		limit = 40 * time.Millisecond
	}
	if elapsed >= limit {
		t.Errorf("five-worktree list with expired snapshot took %v, want below %v", elapsed, limit)
	}
	var checked time.Time
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for checked.IsZero() {
		select {
		case <-poll.C:
			if at, dirty := want(s.run(t, "ls")); at.After(before) && dirty {
				checked = at
			}
		case <-deadline.C:
			t.Fatal("background Git check did not pick up the edit")
		}
	}
	// Explicit refresh may run Git in parallel, so tracing ends before it.
	if e := os.Setenv("GIT_TRACE2_EVENT", ""); e != nil {
		t.Fatal(e)
	}
	if peak, argvs, count := peakGitOverlap(t, trace); count == 0 {
		t.Error("background check traced no Git process")
	} else if peak != 1 {
		t.Errorf("background Git checks overlapped: %d processes at once among %d traced; overlapping argv: %v", peak, count, argvs)
	}
	mustWriteFile(t, server, string(original))
	if at, dirty := want(s.run(t, "ls", "--refresh")); !at.After(checked) || dirty {
		t.Fatalf("explicit refresh did not see the restored file: timestamp %v, dirty %v", at, dirty)
	}
	t.Logf("expired five-worktree list returned in %v; background check saw the edit and explicit refresh saw the restored file", elapsed)
}

// peakGitOverlap reads Git's trace2 event files, one per process, and returns
// the largest number of top-level Git processes alive at once, the argv of
// the processes alive at that moment, and how many processes were traced.
// A process with no atexit event is treated as still running forever.
func peakGitOverlap(t testing.TB, dir string) (int, [][]string, int) {
	t.Helper()
	type span struct {
		start, end time.Time
		argv       []string
		ended      bool
	}
	spans := map[string]*span{}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			var ev struct {
				Event string   `json:"event"`
				Sid   string   `json:"sid"`
				Time  string   `json:"time"`
				Argv  []string `json:"argv"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &ev) != nil || strings.Contains(ev.Sid, "/") {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, ev.Time)
			if err != nil {
				continue
			}
			sp := spans[ev.Sid]
			if sp == nil {
				sp = &span{}
				spans[ev.Sid] = sp
			}
			switch ev.Event {
			case "start":
				sp.start, sp.argv = at, ev.Argv
			case "atexit":
				sp.end, sp.ended = at, true
			}
		}
	}
	var traced []*span
	for _, sp := range spans {
		if !sp.start.IsZero() {
			traced = append(traced, sp)
		}
	}
	peak := 0
	var peakArgv [][]string
	for _, a := range traced {
		var alive [][]string
		for _, b := range traced {
			if !b.start.After(a.start) && (!b.ended || b.end.After(a.start)) {
				alive = append(alive, b.argv)
			}
		}
		if len(alive) > peak {
			peak, peakArgv = len(alive), alive
		}
	}
	return peak, peakArgv, len(traced)
}

func BenchmarkWarmCommands(b *testing.B) {
	s := prepareStack(b)
	s.run(b, "up")
	s.run(b, "ls")
	for _, name := range []string{"detect", "hydrate", "up", "ls"} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if name == "detect" {
					if _, e := gitwt.Detect(s.wt); e != nil {
						b.Fatal(e)
					}
				} else {
					s.run(b, name)
				}
			}
		})
	}
}
