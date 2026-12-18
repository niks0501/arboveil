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
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/supervisor"
)

type manifest struct {
	Reused   bool                       `json:"reused"`
	Services []supervisor.ServiceStatus `json:"services"`
	Profile  string                     `json:"browser_profile_dir"`
	Count    int                        `json:"count"`
	SMTP     int                        `json:"smtp_port"`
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
	if m := s.run(t, "status"); m.SMTP <= 0 || m.SMTP == first.SMTP {
		t.Fatalf("expected replacement SMTP port, got %d", m.SMTP)
	}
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
