package daemon

import (
	"bufio"
	"context"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type redisLog struct {
	mu       sync.Mutex
	commands []string
}

func (l *redisLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.commands
	l.commands = nil
	return out
}

// serveRedis answers each command on ln with what reply returns and records it.
func serveRedis(t *testing.T, ln net.Listener, reply func(selected, command string) string) *redisLog {
	t.Helper()
	log := &redisLog{}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				selected := ""
				number := func() int {
					line, err := r.ReadString('\n')
					if err != nil {
						return -1
					}
					n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
					return n
				}
				for count := number(); count > 0; count = number() {
					cmd := make([]string, count)
					for i := range cmd {
						b := make([]byte, number()+2)
						if _, err := io.ReadFull(r, b); err != nil {
							return
						}
						cmd[i] = string(b[:len(b)-2])
					}
					log.mu.Lock()
					log.commands = append(log.commands, strings.Join(cmd, " "))
					log.mu.Unlock()
					if db, ok := strings.CutPrefix(cmd[0]+" "+cmd[len(cmd)-1], "SELECT "); ok {
						selected = db
					}
					io.WriteString(conn, reply(selected, cmd[0])+"\r\n")
				}
			}()
		}
	}()
	return log
}

// emptyRedis accepts everything and holds no keys except in the occupied database.
func emptyRedis(occupied string) func(string, string) string {
	return func(selected, command string) string {
		switch {
		case command != "DBSIZE":
			return "+OK"
		case selected == occupied:
			return ":3"
		}
		return ":0"
	}
}

func listen(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func startRedisTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	d, err := Start(Options{HomeDir: t.TempDir(), ProxyPort: freeLoopbackPort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	return d
}

func writeEnv(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Intent (cleanup deletes only data it can verify is the worktree's): orphan
// collection, a changed lease and another project's main database stay whole.
func TestRedisFlushOnlyVerifiedData(t *testing.T) {
	d := startRedisTestDaemon(t)
	ln := listen(t, "127.0.0.1:0")
	log := serveRedis(t, ln, emptyRedis(""))
	addr := ln.Addr().String()
	lease := state.AllocateRedis(state.RedisLease{Isolate: true, Endpoint: addr, Mode: "auto"})
	main := t.TempDir()
	writeEnv(t, filepath.Join(main, ".env"), "REDIS_URL=redis://"+addr+"/9\n")
	record := state.WorktreeRecord{WorktreePath: filepath.Join(t.TempDir(), "gone"), MainRepoPath: main, Project: "shop", Slug: "a", Branch: "a"}
	saved, err := d.store.UpsertWorktree(t.Context(), record, lease)
	if err != nil || saved.RedisDB != 1 {
		t.Fatalf("lease %+v (%v)", saved, err)
	}

	port := d.meta.ProxyPort
	flush := func(branch, generation string) (string, string) {
		t.Helper()
		if generation == "" {
			generation, status, err := RedisLeaseGeneration(t.Context(), d.opts.HomeDir, port, saved.WorktreePath, branch)
			if err != nil {
				t.Fatal(err)
			}
			return generation, status
		}
		status, err := FlushRedis(t.Context(), d.opts.HomeDir, port, saved.WorktreePath, branch, generation)
		if err != nil {
			t.Fatal(err)
		}
		return generation, status
	}
	const changed = "skipped: the lease changed during the reset"
	if generation, status := flush("other-branch", ""); generation != "" || status != changed {
		t.Fatalf("another branch: %q %q", generation, status)
	}
	generation, _ := flush("a", "")
	if _, err := d.store.UpsertWorktree(t.Context(), saved, lease); err != nil {
		t.Fatal(err)
	}
	if _, status := flush("a", generation); status != changed {
		t.Fatalf("stale reset: %q", status)
	}
	if got := log.take(); len(got) != 0 {
		t.Fatalf("a changed lease was flushed: %q", got)
	}
	generation, _ = flush("a", "")
	if _, status := flush("a", generation); status != "flushed" {
		t.Fatalf("unchanged lease: %q", status)
	}
	if got, want := log.take(), []string{"SELECT 1", "FLUSHDB ASYNC"}; !slices.Equal(got, want) {
		t.Fatalf("flush sent %q, want %q", got, want)
	}

	// Another project keeps its main database in a file of its own.
	blog := t.TempDir()
	_, redisPort, _ := net.SplitHostPort(addr)
	writeEnv(t, filepath.Join(blog, ".env.local"), "REDIS_URL=redis://localhost:"+redisPort+"/1\n")
	other := state.WorktreeRecord{WorktreePath: blog, MainRepoPath: blog, Project: "blog", Slug: "main", Branch: "main",
		Source: &state.CleanupSource{Files: []string{".env.local"}}}
	if _, err := d.store.UpsertWorktree(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if got, want := d.flushRedis(t.Context(), saved), "skipped: a main checkout may use this database"; got != want {
		t.Fatalf("flush over another main database: %q", got)
	}
	if err := d.store.DeleteWorktree(other.WorktreePath); err != nil {
		t.Fatal(err)
	}

	current := mustLease(t, d, saved.WorktreePath)
	if _, err := d.remove(t.Context(), *current, true); err != nil {
		t.Fatal(err)
	}
	if got := log.take(); len(got) != 0 {
		t.Fatalf("orphan collection sent %q", got)
	}
}

// Intent (assign only databases Redis confirms are empty, and
// sibling isolation): a database holding keys or a server that cannot be asked
// is not assigned, and a released database's services are deregistered.
func TestRedisAssignsOnlyConfirmedEmptyDatabases(t *testing.T) {
	d := startRedisTestDaemon(t)
	ln := listen(t, "127.0.0.1:0")
	serveRedis(t, ln, emptyRedis("1"))
	offline := listen(t, "127.0.0.1:0")
	offline.Close()
	cfg := func(mode string) *config.Config {
		return &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}, Guard: config.GuardConfig{RedisIsolate: true, RedisMode: mode}}
	}
	main := t.TempDir()
	worktree := func(name string) *gitwt.Info {
		return &gitwt.Info{WorktreePath: filepath.Join(t.TempDir(), name), MainRepoPath: main, Branch: name, Slug: name}
	}
	url := func(ln net.Listener) map[string]string {
		return map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()}
	}

	a := worktree("a")
	rec, err := d.register(t.Context(), a, cfg("auto"), url(ln))
	if err != nil || rec.RedisMode != "db" || rec.RedisDB != 2 {
		t.Fatalf("database 1 holds keys: %+v (%v)", rec, err)
	}
	if rec, err := d.register(t.Context(), worktree("b"), cfg("auto"), url(offline)); err != nil || rec.RedisMode != "prefix" {
		t.Fatalf("offline under auto: %+v (%v)", rec, err)
	}
	c := worktree("c")
	if _, err := d.register(t.Context(), c, cfg("db"), url(offline)); err == nil || !strings.Contains(err.Error(), "REDIS_SLOTS_EXHAUSTED") {
		t.Fatalf("offline under db: %v", err)
	}
	if port := d.sinkMgr.SMTPPort(c.WorktreePath); port != 0 {
		t.Fatalf("the refused worktree still listens on %d", port)
	}

	if err := d.store.UpsertService(state.ServiceRecord{WorktreePath: a.WorktreePath, Name: "web"}); err != nil {
		t.Fatal(err)
	}
	running := func() int {
		t.Helper()
		services, err := d.store.ListServices(a.WorktreePath)
		if err != nil {
			t.Fatal(err)
		}
		return len(services)
	}
	if rec, err := d.register(t.Context(), a, cfg("auto"), url(ln)); err != nil || rec.RedisDB != 2 || running() != 1 {
		t.Fatalf("unchanged lease: %+v, %d services (%v)", rec, running(), err)
	}
	if rec, err := d.register(t.Context(), a, cfg("prefix"), url(ln)); err != nil || rec.RedisMode != "prefix" || running() != 0 {
		t.Fatalf("released database: %+v, %d services (%v)", rec, running(), err)
	}
}

// Intent (prefix isolation reaches every worktree): with no env file to write,
// the prefix is in the runtime settings, and the main checkout records its files
// so other projects can stay off its databases.
func TestRedisPrefixWithoutEnvFiles(t *testing.T) {
	d := startRedisTestDaemon(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "commit", "--allow-empty", "-m", "init")
	linked := filepath.Join(t.TempDir(), "feat")
	runGit(t, repo, "worktree", "add", "-b", "feat", linked)
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}, Guard: config.GuardConfig{RedisIsolate: true, RedisMode: "prefix"}}
	cfg.Env.Files = []string{".env.local"}
	hydrate := func(dir string) *Hydration {
		t.Helper()
		info, err := gitwt.Detect(dir)
		if err != nil {
			t.Fatal(err)
		}
		h, err := d.provision(context.Background(), info, cfg, "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	main := hydrate(repo)
	src, err := d.store.Source(main.Worktree.WorktreePath)
	if err != nil || !slices.Equal(src.Files, cfg.Env.Files) {
		t.Fatalf("main checkout source %+v (%v)", src, err)
	}
	cfg.Env.Files = nil
	h := hydrate(linked)
	if got, want := h.MergedEnv["REDIS_PREFIX"], envfile.RedisPrefix(h.Worktree.Slug); got != want {
		t.Fatalf("REDIS_PREFIX %q, want %q", got, want)
	}
}

// Intent (truthful automation across an upgrade): a running older daemon, which
// would ignore Redis settings, is named instead of asked.
func TestOlderDaemonIsNotAsked(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		json.NewEncoder(w).Encode(HealthInfo{OK: true})
	}))
	defer old.Close()
	// daemon.json as v0.2 wrote it, without a protocol, and as the release before this one did.
	for _, protocol := range []any{nil, 1} {
		home := t.TempDir()
		fields := map[string]any{"pid": os.Getpid(), "control_addr": strings.TrimPrefix(old.URL, "http://"), "token": "t"}
		if protocol != nil {
			fields["protocol"] = protocol
		}
		meta, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		writeEnv(t, MetaPath(home), string(meta))
		_, err = Clean(t.Context(), home, 0, "w")
		if err == nil || !strings.Contains(err.Error(), "DAEMON_OUTDATED") {
			t.Fatalf("protocol %v: want DAEMON_OUTDATED, got %v", protocol, err)
		}
		// Its saved environment was never isolated from the database settings.
		_, err = Hydrate(t.Context(), home, &gitwt.Info{WorktreePath: "w"}, &config.Config{}, "", HydrateOptions{NoHydrate: true})
		if err == nil || !strings.Contains(err.Error(), "DAEMON_OUTDATED") {
			t.Fatalf("protocol %v: --no-hydrate: want DAEMON_OUTDATED, got %v", protocol, err)
		}
		_, err = CollectDB(t.Context(), home, 0, DBGCRequest{})
		if err == nil || !strings.Contains(err.Error(), "DAEMON_OUTDATED") {
			t.Fatalf("protocol %v: want DAEMON_OUTDATED, got %v", protocol, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(asked, "/worktree/clean") || slices.Contains(asked, "/db/gc") || slices.Contains(asked, "/hydrate/env") {
		t.Fatalf("the older daemon was asked: %q", asked)
	}
}

// Task intent: --no-hydrate fails closed once the worktree's Redis database is no
// longer the one it was hydrated with, which another worktree may now hold.
func TestNoHydrateRefusesAChangedRedisLease(t *testing.T) {
	d := startRedisTestDaemon(t)
	ln := listen(t, "127.0.0.1:0")
	serveRedis(t, ln, emptyRedis(""))
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "commit", "--allow-empty", "-m", "init")
	linked := filepath.Join(t.TempDir(), "feat")
	runGit(t, repo, "worktree", "add", "-b", "feat", linked)
	url := "redis://" + ln.Addr().String()
	writeEnv(t, filepath.Join(repo, ".env"), "REDIS_URL="+url+"\n")
	info, err := gitwt.Detect(linked)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}, Guard: config.GuardConfig{RedisIsolate: true, RedisMode: "auto"}}
	cfg.Env.Files = []string{".env"}
	hydrate := func(opts HydrateOptions) (*Hydration, error) {
		return Hydrate(t.Context(), d.opts.HomeDir, info, cfg, "", opts)
	}
	first, err := hydrate(HydrateOptions{Exec: true})
	if err != nil || first.RedisDB == 0 {
		t.Fatalf("hydrate: %+v (%v)", first, err)
	}
	reused, err := hydrate(HydrateOptions{Exec: true, NoHydrate: true})
	if err != nil || reused.RedisDB != first.RedisDB {
		t.Fatalf("reuse: %+v (%v)", reused, err)
	}
	released := *cfg
	released.Guard.RedisMode = "prefix"
	if _, err := d.register(t.Context(), info, &released, map[string]string{"REDIS_URL": url}); err != nil {
		t.Fatal(err)
	}
	if h, err := hydrate(HydrateOptions{Exec: true, NoHydrate: true}); err == nil || aperr.From(err).Code != "NOT_HYDRATED" {
		t.Fatalf("reused a released database: %+v (%v)", h, err)
	}
}

// redisProject registers linked worktrees of one main checkout with Redis on.
type redisProject struct {
	t    *testing.T
	d    *Daemon
	main string
}

func (p redisProject) worktree(name string) *gitwt.Info {
	return &gitwt.Info{WorktreePath: filepath.Join(p.t.TempDir(), name), MainRepoPath: p.main, Branch: name, Slug: name}
}

func (p redisProject) register(wt *gitwt.Info, mode string, env map[string]string, files ...string) *state.WorktreeRecord {
	p.t.Helper()
	cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}, Guard: config.GuardConfig{RedisIsolate: true, RedisMode: mode}}
	cfg.Env.Files = files
	rec, err := p.d.register(p.t.Context(), wt, cfg, env)
	if err != nil {
		p.t.Fatal(err)
	}
	return rec
}

// Intent (assign only databases Redis confirms are empty): a path that changed
// branch is checked as a new worktree, and a server that stops qualifying loses
// its number.
func TestRedisLeaseIsCheckedAgain(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	var filled atomic.Bool
	serveRedis(t, ln, func(selected, command string) string {
		if filled.Load() {
			return emptyRedis("1")(selected, command)
		}
		return emptyRedis("")(selected, command)
	})
	env := map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()}
	wt := p.worktree("a")
	if rec := p.register(wt, "auto", env); rec.RedisDB != 1 {
		t.Fatalf("first lease: %+v", rec)
	}
	// The first branch leaves keys behind and another takes the same path.
	filled.Store(true)
	wt.Branch, wt.Slug = "b", "b"
	if rec := p.register(wt, "auto", env); rec.RedisDB != 2 {
		t.Fatalf("the new branch was given the old keys: %+v", rec)
	}
	env["REDIS_URL"] = "rediss://" + ln.Addr().String()
	if rec := p.register(wt, "auto", env); rec.RedisMode != "prefix" || rec.RedisDB != 0 {
		t.Fatalf("a TLS server kept its number: %+v", rec)
	}
}

// Intent (main data is never leased): every configured file's database is
// reserved on its own server, and an unreadable file grants no new number.
func TestRedisReservesEveryFilesDatabases(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	serveRedis(t, ln, emptyRedis(""))
	url := "redis://" + ln.Addr().String()
	writeEnv(t, filepath.Join(p.main, ".env"), "REDIS_URL="+url+"/0\n")
	writeEnv(t, filepath.Join(p.main, ".env.local"), "REDIS_URL="+url+"/1\n")
	env := map[string]string{"REDIS_URL": url + "/0"}
	if rec := p.register(p.worktree("a"), "auto", env, ".env", ".env.local"); rec.RedisDB != 2 {
		t.Fatalf("database 1 belongs to the main checkout: %+v", rec)
	}
	if err := os.Mkdir(filepath.Join(p.main, ".env.broken"), 0o700); err != nil {
		t.Fatal(err)
	}
	if rec := p.register(p.worktree("b"), "auto", env, ".env", ".env.broken"); rec.RedisMode != "prefix" {
		t.Fatalf("a number was granted without reading every file: %+v", rec)
	}

	// A Laravel checkout on another port uses nothing on this one.
	writeEnv(t, filepath.Join(p.main, "artisan"), "")
	elsewhere := map[string]string{"REDIS_URL": "redis://127.0.0.1:6380/0", "REDIS_DB": "2"}
	used, err := p.d.mainDatabases(p.main, nil, elsewhere, "127.0.0.1:6379")
	if err != nil || len(used) != 0 {
		t.Fatalf("port 6379 reserved %v (%v)", used, err)
	}
	// A file naming another server brings that server's cache database with it.
	writeEnv(t, filepath.Join(p.main, ".env.host"), "REDIS_HOST=127.0.0.1\n")
	used, err = p.d.mainDatabases(p.main, []string{".env.host"}, elsewhere, "127.0.0.1:6379")
	if err != nil || !used[1] {
		t.Fatalf("port 6379 reserved %v (%v)", used, err)
	}
}

// Intent (sibling isolation): the database a running arboveil exec command was
// given goes to nobody else and is not emptied under it.
func TestRunningCommandKeepsItsDatabase(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	log := serveRedis(t, ln, emptyRedis(""))
	env := map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()}
	// Cleanup reads the main checkout again to find the server.
	writeEnv(t, filepath.Join(p.main, ".env"), "REDIS_URL="+env["REDIS_URL"]+"\n")
	hold := func(wt *gitwt.Info, rec *state.WorktreeRecord) error {
		h, err := HoldExec(t.Context(), p.d.opts.HomeDir, ExecLease{wt.WorktreePath, wt.Branch, rec.RedisEndpoint, rec.RedisDB})
		if err == nil {
			t.Cleanup(func() { h.Close() })
		}
		return err
	}
	a := p.worktree("a")
	first := p.register(a, "auto", env)
	if err := hold(a, first); err != nil {
		t.Fatal(err)
	}
	p.register(a, "prefix", env)
	// A command hydrated before the change must not start against that lease.
	if err := hold(a, first); err == nil || !strings.Contains(err.Error(), "LEASE_CHANGED") {
		t.Fatalf("stale hold: %v", err)
	}
	b := p.worktree("b")
	held := p.register(b, "auto", env)
	if held.RedisDB != 2 {
		t.Fatalf("a command still uses database 1: %+v", held)
	}
	log.take()
	// Without the hold this lease is flushed.
	if got := p.d.flushRedis(t.Context(), *held); got != "flushed" {
		t.Fatalf("unheld flush: %q", got)
	}
	if got, want := log.take(), []string{"SELECT 2", "FLUSHDB ASYNC"}; !slices.Equal(got, want) {
		t.Fatalf("unheld flush sent %q, want %q", got, want)
	}
	if err := hold(b, held); err != nil {
		t.Fatal(err)
	}
	out, err := p.d.removeLease(t.Context(), *mustLease(t, p.d, b.WorktreePath), false)
	if err != nil || out.RedisFlush != "skipped: a command started by arboveil exec is still running" {
		t.Fatalf("clean under a running command: %q (%v)", out.RedisFlush, err)
	}
	if got := log.take(); len(got) != 0 {
		t.Fatalf("clean sent %q", got)
	}
}

// Intent (small resource footprint): a server that refuses numbered databases is
// asked once.
func TestRedisRefusalIsAskedOnce(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	log := serveRedis(t, ln, func(_, command string) string {
		if command == "SELECT" {
			return "-ERR SELECT is not allowed in cluster mode"
		}
		return "+OK"
	})
	rec := p.register(p.worktree("a"), "auto", map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()})
	if got := log.take(); rec.RedisMode != "prefix" || !slices.Equal(got, []string{"SELECT 15"}) {
		t.Fatalf("mode %q after %q", rec.RedisMode, got)
	}
}

// Intent (assign only databases Redis confirms are empty): a database another
// worktree gives up while the survey runs is not confirmed empty.
func TestRedisDatabaseReleasedDuringSurveyIsSkipped(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	var release atomic.Pointer[func()]
	serveRedis(t, ln, func(selected, command string) string {
		if command == "DBSIZE" && selected == "1" {
			if f := release.Swap(nil); f != nil {
				(*f)()
			}
		}
		return emptyRedis("")(selected, command)
	})
	env := map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()}
	holder := p.register(p.worktree("a"), "auto", env)
	drop := func() {
		if err := p.d.store.DeleteWorktree(holder.WorktreePath); err != nil {
			t.Error(err)
		}
	}
	release.Store(&drop)
	if rec := p.register(p.worktree("b"), "auto", env); rec.RedisDB != 2 {
		t.Fatalf("database 1 changed hands during the survey: %+v", rec)
	}
}

// Intent (assign only databases Redis confirms are empty): no other worktree is
// given, uses and releases a database between a survey and the lease it grants.
func TestRedisNoGrantInsideAnotherSurvey(t *testing.T) {
	p := redisProject{t, startRedisTestDaemon(t), t.TempDir()}
	ln := listen(t, "127.0.0.1:0")
	var during atomic.Pointer[func()]
	serveRedis(t, ln, func(selected, command string) string {
		if command == "DBSIZE" && selected == "1" {
			if f := during.Swap(nil); f != nil {
				(*f)()
			}
		}
		return emptyRedis("")(selected, command)
	})
	env := map[string]string{"REDIS_URL": "redis://" + ln.Addr().String()}
	other := p.worktree("a")
	given := make(chan int, 1)
	meanwhile := func() {
		go func() {
			cfg := &config.Config{Project: "shop", Database: config.DatabaseConfig{Mode: "none"}, Guard: config.GuardConfig{RedisIsolate: true, RedisMode: "auto"}}
			rec, err := p.d.register(t.Context(), other, cfg, env)
			if err != nil {
				t.Error(err)
				given <- 0
				return
			}
			db := rec.RedisDB
			cfg.Guard.RedisMode = "prefix"
			if _, err := p.d.register(t.Context(), other, cfg, env); err != nil {
				t.Error(err)
			}
			given <- db
		}()
		// Long enough for an unblocked grant and release, within the survey's deadline.
		select {
		case db := <-given:
			given <- db
		case <-time.After(250 * time.Millisecond):
		}
	}
	during.Store(&meanwhile)
	rec := p.register(p.worktree("b"), "auto", env)
	if db := <-given; db == rec.RedisDB {
		t.Fatalf("database %d was used and released during the survey that granted it", db)
	}
}
