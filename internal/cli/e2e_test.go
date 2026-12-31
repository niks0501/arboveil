package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/supervisor"
	_ "modernc.org/sqlite"
)

func buildTestBinary(t *testing.T) string {
	t.Helper()
	binName := "arboveil"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	outPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", outPath, "../../cmd/arboveil")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build arboveil binary: %v\n%s", err, string(out))
	}
	return outPath
}

func runCLI(t *testing.T, bin, cwd, homeDir string, args ...string) (int, string, string) {
	t.Helper()
	fullArgs := append([]string{"--cwd", cwd, "--home", homeDir}, args...)
	cmd := exec.Command(bin, fullArgs...)
	// Closed stdin verifies strict non-TTY safety (no interactive hangs).
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("failed to execute %v: %v", fullArgs, err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func runGitClean(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	// Clear ambient GIT_AUTHOR_* / GIT_COMMITTER_* so test repo commits are deterministic and self-contained.
	var cleanEnv []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_AUTHOR_") || strings.HasPrefix(kv, "GIT_COMMITTER_") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	cleanEnv = append(cleanEnv,
		"GIT_AUTHOR_NAME=Arboveil Test",
		"GIT_AUTHOR_EMAIL=test@arboveil.local",
		"GIT_COMMITTER_NAME=Arboveil Test",
		"GIT_COMMITTER_EMAIL=test@arboveil.local",
	)
	cmd.Env = cleanEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func pickFreePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return p
}

// Verifies the agent CLI contract: non-TTY safety, masked secrets, Prompt-to-Setup onboarding, and self-healing error envelopes.
func TestE2E_AgentContractAndOnboarding(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()

	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, "package.json"), `{"name":"contract-app","scripts":{"start":"node server.js"}}`)
	mustWriteFile(t, filepath.Join(repoDir, "package-lock.json"), `{"name":"contract-app","lockfileVersion":3}`)
	const rawSecret = "sk_live_never_leak_this_secret_999"
	mustWriteFile(t, filepath.Join(repoDir, ".env"), "APP_URL=http://localhost:3000\nSTRIPE_SECRET="+rawSecret+"\nDB_CONNECTION=sqlite\n")
	runGitClean(t, repoDir, "add", "package.json", "package-lock.json")
	runGitClean(t, repoDir, "commit", "-m", "initial")

	// 1. inspect --json returns pure JSON, detects live key, never leaks raw secret.
	code, out, errOut := runCLI(t, bin, repoDir, homeDir, "inspect", "--json")
	if code != 0 {
		t.Fatalf("inspect failed (code=%d): stdout=%s stderr=%s", code, out, errOut)
	}
	if strings.Contains(out, rawSecret) || strings.Contains(errOut, rawSecret) {
		t.Fatalf("SECRET LEAKED in inspect output!")
	}
	var inspectRes struct {
		OK              bool `json:"ok"`
		LiveKeyWarnings []struct {
			Key string `json:"key"`
		} `json:"live_key_warnings"`
		Questions []struct {
			ID string `json:"id"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(out), &inspectRes); err != nil {
		t.Fatalf("inspect --json did not emit pure valid JSON: %v\nstdout:\n%s", err, out)
	}
	if !inspectRes.OK || len(inspectRes.LiveKeyWarnings) != 1 || len(inspectRes.Questions) < 2 {
		t.Fatalf("unexpected inspect payload: %+v", inspectRes)
	}

	// 2. Non-TTY init without --from-json or --defaults fails cleanly with { code, reason, fix_command } and NEVER hangs.
	code, out, _ = runCLI(t, bin, repoDir, homeDir, "init", "--json")
	if code == 0 {
		t.Fatalf("expected non-TTY init without flags to fail")
	}
	var errEnv struct {
		OK         bool   `json:"ok"`
		Code       string `json:"code"`
		Reason     string `json:"reason"`
		FixCommand string `json:"fix_command"`
	}
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("error envelope is not valid JSON: %v\n%s", err, out)
	}
	if errEnv.OK || errEnv.Code != "NON_INTERACTIVE_INIT" || errEnv.FixCommand == "" {
		t.Fatalf("unexpected self-healing error envelope: %+v", errEnv)
	}

	// 3. init --from-json writes arboveil.toml and updates .gitignore.
	answersPath := filepath.Join(t.TempDir(), "answers.json")
	mustWriteFile(t, answersPath, `{"project":"contract-app","database_mode":"sqlite-backup","deps_strategy":"auto","default_policy":"copy-safe"}`)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "init", "--from-json", answersPath, "--json")
	if code != 0 {
		t.Fatalf("init --from-json failed: %s / %s", out, errOut)
	}
	var initRes struct {
		OK               bool   `json:"ok"`
		ConfigPath       string `json:"config_path"`
		GitignoreUpdated bool   `json:"gitignore_updated"`
	}
	if err := json.Unmarshal([]byte(out), &initRes); err != nil || !initRes.OK || !initRes.GitignoreUpdated {
		t.Fatalf("unexpected init result: err=%v raw=%s", err, out)
	}

	// 4. integrate --json writes .agents/skills/arboveil/SKILL.md and AGENTS.md.
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "integrate", "--json")
	if code != 0 {
		t.Fatalf("integrate failed: %s / %s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".agents", "skills", "arboveil", "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md generated: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md generated: %v", err)
	}

	// 5. doctor --json validates config & flags live keys while masking secrets.
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor failed: %s / %s", out, errOut)
	}
	if strings.Contains(out, rawSecret) || strings.Contains(errOut, rawSecret) {
		t.Fatalf("SECRET LEAKED in doctor output!")
	}
	var docRes struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal([]byte(out), &docRes); err != nil || !docRes.OK {
		t.Fatalf("doctor --json invalid or not ok: %v\n%s", err, out)
	}
}

// Verifies 5 parallel worktrees boot concurrently without collisions, hydrate in <200ms when warm, capture 5xx traces and inbox messages, reset DBs, and reap deleted-worktree orphans.
func TestE2E_FiveParallelWorktreesTraceInboxResetAndGC(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}

	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() {
		_, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json")
		_ = deps.ClearReadOnlyTree(filepath.Join(homeDir, "deps"))
	}()

	repoDir := t.TempDir()
	proxyPort := pickFreePort(t)

	runGitClean(t, repoDir, "init", "-b", "main")

	// Copy node-sqlite fixture server.js into the temporary git repo.
	fixtureServer, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "node-sqlite", "server.js"))
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repoDir, "server.js"), string(fixtureServer))
	mustWriteFile(t, filepath.Join(repoDir, "package.json"), `{"name":"parallel-app","version":"1.0.0"}`)
	mustWriteFile(t, filepath.Join(repoDir, "package-lock.json"), `{"name":"parallel-app","lockfileVersion":3}`)
	mustWriteFile(t, filepath.Join(repoDir, "node_modules", "sample-lib", "index.js"), "module.exports = 1;\n")
	// A numbered database is assigned only on a named server that reports it empty.
	mustWriteFile(t, filepath.Join(repoDir, ".env"), "APP_URL=http://localhost:3000\nCACHE_PREFIX=parapp\nDB_CONNECTION=sqlite\nDB_DATABASE=database/golden.sqlite\nREDIS_URL=redis://"+startFakeRedis(t).Addr().String()+"\n")

	// Seed a real WAL-mode golden SQLite database.
	goldenPath := filepath.Join(repoDir, "database", "golden.sqlite")
	_ = os.MkdirAll(filepath.Dir(goldenPath), 0o755)
	gdb, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)", filepath.ToSlash(goldenPath)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gdb.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT); INSERT INTO notes (body) VALUES ('golden-seed');`); err != nil {
		t.Fatal(err)
	}
	_ = gdb.Close()

	tomlCfg := fmt.Sprintf(`version = 2
project = "parapp"

[proxy]
port = %d

[env]
files = [".env"]
default_policy = "copy-safe"
rewrite = { APP_URL = "${ORIGIN}" }
suffix = ["CACHE_PREFIX"]

[services.api]
cmd = "node server.js"
ready = "http://127.0.0.1:${PORT}/health"
route = "/"

[deps]
strategy = "hash-pool"
paths = ["node_modules"]
lockfiles = ["package-lock.json"]

[database]
mode = "sqlite-backup"
env_key = "DB_DATABASE"
golden_path = "database/golden.sqlite"

[guard]
mail_sink = true
webhook_sink = true
redis_isolate = true
storage_isolate = true
block_live_keys = true
`, proxyPort)
	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"), tomlCfg)
	mustWriteFile(t, filepath.Join(repoDir, ".gitignore"), ".env\nnode_modules/\n.arboveil/\n")

	runGitClean(t, repoDir, "add", "server.js", "package.json", "package-lock.json", "arboveil.toml", ".gitignore")
	runGitClean(t, repoDir, "commit", "-m", "initial fixture")

	// Start daemon once beforehand so the 5 parallel agents race against the shared daemon + SQLite WAL state.
	code, out, errOut := runCLI(t, bin, repoDir, homeDir, "daemon", "--proxy-port", fmt.Sprintf("%d", proxyPort), "--json")
	if code != 0 {
		t.Fatalf("failed to start daemon: %s / %s", out, errOut)
	}

	// Create 5 git worktrees.
	wtDirs := make([]string, 5)
	wtParent := t.TempDir()
	for i := 0; i < 5; i++ {
		wtPath := filepath.Join(wtParent, fmt.Sprintf("wt-%d", i+1))
		runGitClean(t, repoDir, "worktree", "add", "-b", fmt.Sprintf("feat/task-%d", i+1), wtPath)
		wtDirs[i] = wtPath
	}

	// Launch `arboveil up --json` concurrently across all 5 worktrees!
	type upResult struct {
		Origin     string `json:"origin"`
		InboxURL   string `json:"inbox_url"`
		WebhookURL string `json:"webhook_url"`
		SMTPPort   int    `json:"smtp_port"`
		RedisDB    int    `json:"redis_db"`
		HydrateMS  int64  `json:"hydrate_ms"`
		Database   struct {
			DBPath string `json:"db_path"`
		} `json:"database"`
		Services []struct {
			Name string `json:"name"`
			Port int    `json:"port"`
			PID  int    `json:"pid"`
		} `json:"services"`
	}
	results := make([]upResult, 5)
	errs := make([]error, 5)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c, o, eo := runCLI(t, bin, wtDirs[idx], homeDir, "up", "--json")
			if c != 0 {
				errs[idx] = fmt.Errorf("wt-%d up failed (code=%d): stdout=%s stderr=%s", idx+1, c, o, eo)
				return
			}
			if err := json.Unmarshal([]byte(o), &results[idx]); err != nil {
				errs[idx] = fmt.Errorf("wt-%d invalid JSON: %v\n%s", idx+1, err, o)
			}
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent up[%d] failed: %v", i, e)
		}
	}

	// Assert 0 port, origin, DB, SMTP, and Redis collisions across all 5 worktrees.
	origins := map[string]bool{}
	ports := map[int]bool{}
	dbs := map[string]bool{}
	redisDBs := map[int]bool{}
	smtpPorts := map[int]bool{}

	for i, r := range results {
		if origins[r.Origin] {
			t.Fatalf("collision on origin %s", r.Origin)
		}
		origins[r.Origin] = true
		if len(r.Services) != 1 {
			t.Fatalf("wt-%d expected 1 service, got %d", i+1, len(r.Services))
		}
		p := r.Services[0].Port
		if ports[p] || p <= 0 {
			t.Fatalf("collision or invalid port %d", p)
		}
		ports[p] = true
		if dbs[r.Database.DBPath] || r.Database.DBPath == "" {
			t.Fatalf("collision or empty DBPath %q", r.Database.DBPath)
		}
		dbs[r.Database.DBPath] = true
		if redisDBs[r.RedisDB] || r.RedisDB <= 0 {
			t.Fatalf("collision or invalid RedisDB %d", r.RedisDB)
		}
		redisDBs[r.RedisDB] = true
		if !strings.HasPrefix(r.WebhookURL, "http://127.0.0.1:") || !strings.Contains(r.WebhookURL, "/_arboveil/inbox/") {
			t.Fatalf("wt-%d expected loopback 127.0.0.1 webhook_url, got %q", i+1, r.WebhookURL)
		}
		if smtpPorts[r.SMTPPort] || r.SMTPPort <= 0 {
			t.Fatalf("collision or invalid SMTPPort %d", r.SMTPPort)
		}
		smtpPorts[r.SMTPPort] = true

		// Hit each worktree's live *.localhost origin and verify it routes to the right service.
		client := localhostHTTPClient()
		resp, err := client.Get(r.Origin + "/health")
		if err != nil {
			t.Fatalf("GET %s/health failed: %v", r.Origin, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), fmt.Sprintf("feat-task-%d", i+1)) {
			t.Fatalf("unexpected health response for wt-%d: status=%d body=%s", i+1, resp.StatusCode, string(body))
		}
	}

	// Verify warm hydration meets the <200ms plan target on wt-1.
	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "hydrate", "--json")
	if code != 0 {
		t.Fatalf("warm hydrate failed: %s / %s", out, errOut)
	}
	var warmRes struct {
		DurationMS int64 `json:"duration_ms"`
	}
	if err := json.Unmarshal([]byte(out), &warmRes); err != nil {
		t.Fatalf("invalid warm hydrate JSON: %v", err)
	}
	if warmRes.DurationMS >= 200 {
		t.Fatalf("warm hydrate exceeded 200ms target: %dms", warmRes.DurationMS)
	}

	// Trigger HTTP 500 on wt-1 and verify `arboveil trace --errors --json` correlates body + stderr stack trace.
	httpClient := localhostHTTPClient()
	resp, err := httpClient.Get(results[0].Origin + "/boom")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 500 {
		t.Fatalf("expected 500 from /boom, got %d", resp.StatusCode)
	}
	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "trace", "--errors", "--json")
	if code != 0 {
		t.Fatalf("trace --errors failed: %s / %s", out, errOut)
	}
	var traceRes struct {
		OK     bool `json:"ok"`
		Traces []struct {
			Status          int      `json:"status"`
			Path            string   `json:"path"`
			ResponseSnippet string   `json:"response_snippet"`
			StderrLines     []string `json:"stderr_lines"`
		} `json:"traces"`
	}
	if err := json.Unmarshal([]byte(out), &traceRes); err != nil || !traceRes.OK || len(traceRes.Traces) != 1 {
		t.Fatalf("unexpected trace output: %v\n%s", err, out)
	}
	if !strings.Contains(traceRes.Traces[0].ResponseSnippet, "internal checkout failure") ||
		len(traceRes.Traces[0].StderrLines) == 0 ||
		!strings.Contains(strings.Join(traceRes.Traces[0].StderrLines, "\n"), "checkoutToken is not defined") {
		t.Fatalf("expected correlated 500 body + stderr stack trace, got %+v", traceRes.Traces[0])
	}

	// Trigger SMTP email & HTTP webhook from wt-1 and verify `arboveil inbox --json`.
	for _, ep := range []string{"/send-mail", "/send-webhook"} {
		r, gerr := httpClient.Get(results[0].Origin + ep)
		if gerr != nil || r.StatusCode != 200 {
			t.Fatalf("GET %s failed: err=%v status=%v", ep, gerr, r)
		}
		_ = r.Body.Close()
	}
	// The one-shot status contract includes captured side effects and correlated 5xx logs.
	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "status", "--json")
	var status struct {
		Unread int `json:"inbox_unread"`
		Recent []struct {
			Status int
			Stderr []string `json:"stderr_lines"`
		} `json:"recent_5xx"`
	}
	if e := json.Unmarshal([]byte(out), &status); code != 0 || e != nil || status.Unread != 2 || len(status.Recent) != 1 || status.Recent[0].Status != 500 || !strings.Contains(strings.Join(status.Recent[0].Stderr, " "), "checkoutToken is not defined") {
		t.Fatalf("incomplete status: %s / %s (%v)", out, errOut, e)
	}

	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "inbox", "--json")
	if code != 0 {
		t.Fatalf("inbox failed: %s / %s", out, errOut)
	}
	if !strings.Contains(out, "Welcome from") || !strings.Contains(out, "order.paid") {
		t.Fatalf("expected both SMTP email and webhook in inbox JSON, got:\n%s", out)
	}

	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "status", "--json")
	status.Unread = -1
	if e := json.Unmarshal([]byte(out), &status); code != 0 || e != nil || status.Unread != 0 {
		t.Fatalf("inbox listing did not mark captures read: %s / %s (%v)", out, errOut, e)
	}

	// Replace the old branch clone, as selected in review, without affecting the golden seed.
	runGitClean(t, wtDirs[0], "switch", "--detach")
	code, out, errOut = runCLI(t, bin, wtDirs[0], homeDir, "hydrate", "--json")
	var replacement struct {
		Database struct {
			DBPath string `json:"db_path"`
		}
	}
	if e := json.Unmarshal([]byte(out), &replacement); code != 0 || e != nil || replacement.Database.DBPath == "" || replacement.Database.DBPath == results[0].Database.DBPath {
		t.Fatalf("no replacement clone: %s / %s (%v)", out, errOut, e)
	}
	if _, e := os.Stat(results[0].Database.DBPath); !os.IsNotExist(e) {
		t.Fatalf("old clone was not retired: %v", e)
	}
	replacementDB, e := sql.Open("sqlite", replacement.Database.DBPath)
	if e != nil {
		t.Fatal(e)
	}
	defer replacementDB.Close()
	var seed string
	e = replacementDB.QueryRow("SELECT body FROM notes WHERE id=1").Scan(&seed)
	replacementDB.Close()
	if e != nil || seed != "golden-seed" {
		t.Fatalf("replacement seed %q: %v", seed, e)
	}

	// Clean worktrees 1..4 and verify orphan GC stops the remaining process.

	for i := 0; i < 4; i++ {
		c, o, eo := runCLI(t, bin, wtDirs[i], homeDir, "clean", "--json")
		if c != 0 {
			t.Fatalf("clean wt-%d failed: %s / %s", i+1, o, eo)
		}
	}

	wt5PID := results[4].Services[0].PID
	if !supervisor.IsPIDAlive(wt5PID) {
		t.Fatalf("expected wt-5 service pid %d alive before orphan GC", wt5PID)
	}
	// Simulate an external harness removing wt-5's git worktree entry while the dev server still holds cwd on Windows.
	if err := os.RemoveAll(filepath.Join(repoDir, ".git", "worktrees", "wt-5")); err != nil {
		t.Fatalf("failed to remove git worktree metadata for wt-5: %v", err)
	}

	// Running `arboveil ls --json` triggers synchronous GC reconciliation in the daemon!
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "ls", "--json")
	if code != 0 {
		t.Fatalf("ls after orphan removal failed: %s / %s", out, errOut)
	}
	if !strings.Contains(out, "feat-task-5") {
		t.Fatalf("expected reaped orphan reported in ls --json, got:\n%s", out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && supervisor.IsPIDAlive(wt5PID) {
		time.Sleep(50 * time.Millisecond)
	}
	if supervisor.IsPIDAlive(wt5PID) {
		t.Fatalf("orphan GC failed to terminate wt-5 service pid %d", wt5PID)
	}
}

func localhostHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if host, p, err := net.SplitHostPort(addr); err == nil {
					if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
						addr = net.JoinHostPort("127.0.0.1", p)
					}
				}
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}
}

func mustWriteFile(t testing.TB, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Verifies main-checkout non-destructive protection for .env/deps/DB and single-JSON-document output on non-zero exec exit.
func TestE2E_MainCheckoutNonDestructiveAndExecSingleJSON(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json") }()

	repoDir := t.TempDir()
	proxyPort := pickFreePort(t)
	runGitClean(t, repoDir, "init", "-b", "main")

	origEnv := "APP_URL=http://localhost:8000\nSTRIPE_SECRET=sk_live_main_preserve_999999\nDB_DATABASE=database/golden.sqlite\n"
	mustWriteFile(t, filepath.Join(repoDir, ".env"), origEnv)
	mustWriteFile(t, filepath.Join(repoDir, "node_modules", "pkg", "index.js"), "module.exports = 1;\n")
	mustWriteFile(t, filepath.Join(repoDir, "package-lock.json"), `{"lockfileVersion":3}`)
	goldenPath := filepath.Join(repoDir, "database", "golden.sqlite")
	if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
		t.Fatalf("create golden DB directory: %v", err)
	}
	gdb, err := sql.Open("sqlite", fmt.Sprintf("file:%s", filepath.ToSlash(goldenPath)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gdb.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`); err != nil {
		_ = gdb.Close()
		t.Fatalf("seed golden DB: %v", err)
	}
	var seedID int
	if err := gdb.QueryRow(`SELECT id FROM t WHERE id = 1`).Scan(&seedID); err != nil || seedID != 1 {
		_ = gdb.Close()
		t.Fatalf("verify seeded row in golden DB: id=%d err=%v", seedID, err)
	}
	if err := gdb.Close(); err != nil {
		t.Fatalf("close golden DB: %v", err)
	}
	origDBBytes, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}

	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "maincheck"

[proxy]
port = %d

[env]
files = [".env"]
default_policy = "strict"
rewrite = { APP_URL = "${ORIGIN}" }

[deps]
strategy = "hash-pool"
paths = ["node_modules"]
lockfiles = ["package-lock.json"]

[database]
mode = "sqlite-backup"
env_key = "DB_DATABASE"
golden_path = "database/golden.sqlite"

[guard]
mail_sink = true
redis_isolate = true
block_live_keys = true
`, proxyPort))
	runGitClean(t, repoDir, "add", "arboveil.toml", "package-lock.json")
	runGitClean(t, repoDir, "commit", "-m", "init")

	// Run hydrate in the main checkout and verify .env, node_modules, and golden DB remain untouched.
	code, out, errOut := runCLI(t, bin, repoDir, homeDir, "hydrate", "--json")
	if code != 0 {
		t.Fatalf("main hydrate failed: %s / %s", out, errOut)
	}
	if strings.Contains(out, "sk_live_main_preserve_999999") {
		t.Fatalf("live key leaked in hydrate output")
	}
	if gotEnv, _ := os.ReadFile(filepath.Join(repoDir, ".env")); string(gotEnv) != origEnv {
		t.Fatalf("main checkout .env was modified!\ngot:\n%s\nwant:\n%s", string(gotEnv), origEnv)
	}
	if isJ, _ := deps.IsJunction(filepath.Join(repoDir, "node_modules")); isJ {
		t.Fatalf("main checkout node_modules must not be replaced by a junction")
	}
	if gotDB, _ := os.ReadFile(goldenPath); !bytes.Equal(gotDB, origDBBytes) {
		t.Fatalf("main checkout golden DB was modified")
	}

	// Verify exec --json with a non-zero exit emits strictly ONE valid JSON document on stdout.
	code, out, _ = runCLI(t, bin, repoDir, homeDir, "exec", "--json", "--", "node", "-e", "console.error('boom'); process.exit(3)")
	if code != 3 {
		t.Fatalf("expected exit code 3, got %d (out=%s)", code, out)
	}
	dec := json.NewDecoder(strings.NewReader(out))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("exec --json did not emit valid JSON: %v\n%s", err, out)
	}
	if doc["ok"] != false || doc["code"] != "EXEC_NONZERO_EXIT" {
		t.Fatalf("unexpected exec JSON payload: %+v", doc)
	}
	var second any
	if err := dec.Decode(&second); err != io.EOF {
		t.Fatalf("exec --json emitted a second JSON document on stdout:\n%s", out)
	}
}

// Verifies the Laravel + Vite ES module fixture boots cleanly, proxies WebSocket HMR upgrades through *.localhost, and isolates public/hot.
func TestE2E_LaravelViteFixtureHMRAndPublicHot(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json") }()

	repoDir := t.TempDir()
	proxyPort := pickFreePort(t)
	runGitClean(t, repoDir, "init", "-b", "main")

	viteSrc, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "laravel-vite-mysql", "vite-hmr-server.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repoDir, "vite-hmr-server.mjs"), string(viteSrc))
	mustWriteFile(t, filepath.Join(repoDir, "public", "index.php"), "<?php echo 'ok';\n")
	mustWriteFile(t, filepath.Join(repoDir, ".env"), "APP_URL=http://localhost:8000\n")
	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "laravite"

[proxy]
port = %d

[env]
files = [".env"]
rewrite = { APP_URL = "${ORIGIN}" }

[services.vite]
cmd = "node vite-hmr-server.mjs"
ready = "tcp://127.0.0.1:${PORT}"
hmr = true
route = "/"
`, proxyPort))
	runGitClean(t, repoDir, "add", ".")
	runGitClean(t, repoDir, "commit", "-m", "init")

	wtDir := filepath.Join(t.TempDir(), "wt-vite")
	runGitClean(t, repoDir, "worktree", "add", "-b", "feat/hmr", wtDir)

	code, out, errOut := runCLI(t, bin, wtDir, homeDir, "up", "--json")
	if code != 0 {
		t.Fatalf("up failed on laravel-vite fixture: %s / %s", out, errOut)
	}
	var upResp struct {
		Origin   string `json:"origin"`
		Services []struct {
			Name   string `json:"name"`
			Origin string `json:"origin"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(out), &upResp); err != nil || len(upResp.Services) != 1 {
		t.Fatalf("invalid up JSON: %v\n%s", err, out)
	}

	// Verify public/hot contains this worktree's isolated Vite *.localhost origin.
	hotBytes, err := os.ReadFile(filepath.Join(wtDir, "public", "hot"))
	if err != nil || strings.TrimSpace(string(hotBytes)) != upResp.Services[0].Origin {
		t.Fatalf("expected public/hot=%q, got %q (err=%v)", upResp.Services[0].Origin, string(hotBytes), err)
	}

	// Verify HTTP /__vite_ping through *.localhost proxy.
	resp, err := localhostHTTPClient().Get(upResp.Origin + "/__vite_ping")
	if err != nil {
		t.Fatal(err)
	}
	pingBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(pingBody), "pong:feat-hmr") {
		t.Fatalf("unexpected /__vite_ping response: %d %q", resp.StatusCode, string(pingBody))
	}

	// Verify real WebSocket HMR upgrade through *.localhost proxy.
	host := strings.TrimPrefix(upResp.Origin, "http://")
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", host)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 WebSocket upgrade from vite-hmr-server.mjs, got %q (err=%v)", statusLine, err)
	}

	_, _, _ = runCLI(t, bin, wtDir, homeDir, "clean", "--json")
}
