package cli_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/niks0501/arboveil/internal/gitwt"
)

type fakeRedis struct {
	net.Listener
	mu       sync.Mutex
	commands []string
}

func startFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRedis{Listener: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeRedis) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		head, err := r.ReadString('\n')
		if err != nil {
			return
		}
		count, _ := strconv.Atoi(strings.TrimSpace(head[1:]))
		var cmd []string
		for range count {
			size, err := r.ReadString('\n')
			if err != nil {
				return
			}
			n, _ := strconv.Atoi(strings.TrimSpace(size[1:]))
			b := make([]byte, n+2)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			cmd = append(cmd, string(b[:n]))
		}
		f.mu.Lock()
		f.commands = append(f.commands, strings.Join(cmd, " "))
		f.mu.Unlock()
		if cmd[0] == "DBSIZE" {
			io.WriteString(conn, ":0\r\n")
			continue
		}
		io.WriteString(conn, "+OK\r\n")
	}
}

func (f *fakeRedis) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.commands
	f.commands = nil
	return out
}

// Intent (20+ parallel worktrees without Redis collisions): db reset and clean empty only the worktree's own database
// and report it, and clean still succeeds with the server gone.
func TestRedisFlushOnResetAndClean(t *testing.T) {
	redis := startFakeRedis(t)
	bin := buildTestBinary(t)
	home, repo := t.TempDir(), t.TempDir()
	port := pickFreePort(t)
	t.Setenv("ARBOVEIL_PROXY_PORT", strconv.Itoa(port))
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), `version=2
project="shop"
[env]
files=[".env"]
[database]
mode="sqlite-backup"
golden_path="shop.sqlite"
[deps]
strategy="none"
[guard]
redis_isolate=true
`)
	// The main checkout works in database 1, so no worktree may be given it.
	mustWriteFile(t, filepath.Join(repo, ".env"), "DB_DATABASE=shop.sqlite\nREDIS_URL=redis://"+redis.Addr().String()+"/1\n")
	mustWriteFile(t, filepath.Join(repo, "shop.sqlite"), "")
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "shop")
	schemas, seen := loadAllSchemas(t), map[string]bool{}
	worktree := func(branch string) string {
		dir := filepath.Join(t.TempDir(), branch)
		runGitClean(t, repo, "worktree", "add", "-b", branch, dir)
		return dir
	}
	run := func(dir, schema string, args ...string) map[string]any {
		t.Helper()
		code, out, errOut := runCLI(t, bin, dir, home, append(args, "--json")...)
		if code != 0 {
			t.Fatalf("%v: %s / %s", args, out, errOut)
		}
		validateAgainstSchema(t, schemas, seen, schema, out)
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	// Windows cannot remove the binary while its daemon runs.
	t.Cleanup(func() { _, _, _ = runCLI(t, bin, t.TempDir(), home, "daemon", "stop", "--json") })

	a, b := worktree("a"), worktree("b")
	if got := run(a, "hydrate.schema.json", "hydrate")["redis_db"]; got != float64(2) {
		t.Fatalf("first worktree redis_db %v, want 2", got)
	}
	if got := run(b, "hydrate.schema.json", "hydrate")["redis_db"]; got != float64(3) {
		t.Fatalf("second worktree redis_db %v, want 3", got)
	}
	// Assigning the databases asked about them; only what follows is under test.
	redis.take()

	if got := run(a, "db-reset.schema.json", "db", "reset")["redis_flush"]; got != "flushed" {
		t.Fatalf("db reset redis_flush %v", got)
	}
	if got, want := redis.take(), []string{"SELECT 2", "FLUSHDB ASYNC"}; !slices.Equal(got, want) {
		t.Fatalf("db reset sent %q, want %q", got, want)
	}
	if got := run(b, "clean.schema.json", "clean")["redis_flush"]; got != "flushed" {
		t.Fatalf("clean redis_flush %v", got)
	}
	if got, want := redis.take(), []string{"SELECT 3", "FLUSHDB ASYNC"}; !slices.Equal(got, want) {
		t.Fatalf("clean sent %q, want %q", got, want)
	}

	redis.Close()
	got, _ := run(a, "clean.schema.json", "clean")["redis_flush"].(string)
	if !strings.HasPrefix(got, "failed: ") {
		t.Fatalf("offline clean redis_flush %q", got)
	}
	if _, err := os.Stat(filepath.Join(a, ".env")); err != nil {
		t.Fatal(err)
	}
}

// Intent (truthful automation across an upgrade): a reset that an older daemon
// cannot finish changes no data.
func TestOlderDaemonStopsResetBeforeData(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer old.Close()
	bin := buildTestBinary(t)
	home, repo := t.TempDir(), t.TempDir()
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), `version=2
project="shop"
[env]
files=[".env"]
[database]
mode="sqlite-backup"
golden_path="shop.sqlite"
[deps]
strategy="none"
[guard]
redis_isolate=true
`)
	mustWriteFile(t, filepath.Join(repo, ".env"), "DB_DATABASE=shop.sqlite\nREDIS_URL=redis://127.0.0.1:6379\n")
	mustWriteFile(t, filepath.Join(repo, "shop.sqlite"), "")
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "shop")
	dir := filepath.Join(t.TempDir(), "a")
	runGitClean(t, repo, "worktree", "add", "-b", "a", dir)
	// The worktree's own clone, which a reset replaces.
	info, err := gitwt.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(dir, ".arboveil", "db", info.Slug+".sqlite")
	if err := os.MkdirAll(filepath.Dir(clone), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, clone, "local rows")
	// daemon.json as v0.2 wrote it: no protocol.
	meta, err := json.Marshal(map[string]any{"pid": os.Getpid(), "control_addr": strings.TrimPrefix(old.URL, "http://"), "token": "t"})
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(home, "daemon.json"), string(meta))

	code, out, errOut := runCLI(t, bin, dir, home, "db", "reset", "--json")
	if got, err := os.ReadFile(clone); err != nil || string(got) != "local rows" {
		t.Fatalf("the database changed: %q (%v)", got, err)
	}
	if code == 0 || !strings.Contains(out+errOut, "DAEMON_OUTDATED") {
		t.Fatalf("exit %d: %s / %s", code, out, errOut)
	}
}
