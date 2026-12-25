package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// A tree like a test runner's: the command starts a grandchild that records its
// PID and never exits, holding the inherited output open. "detached" gives the
// grandchild a session of its own, as browsers and servers often have;
// "stubborn" makes both ignore the first signal.
const spawnTreeJS = `
const { spawn } = require("node:child_process");
const [pidFile, mode = ""] = process.argv.slice(2);
const ignore = mode === "stubborn" ? "process.on('SIGTERM', () => {}); process.on('SIGINT', () => {});" : "";
eval(ignore);
spawn(process.execPath, ["-e", ignore + "require('fs').writeFileSync(process.argv[1], String(process.pid)); setInterval(() => {}, 1000)", pidFile],
  mode === "detached" ? { stdio: "ignore", detached: true } : { stdio: "inherit" }).unref();
setInterval(() => {}, 1000);
`

// execRepo is a committed repository with one linked worktree, ready for exec.
func execRepo(t *testing.T) (bin, main, worktree, home string) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	bin, home = buildTestBinary(t), t.TempDir()
	root := t.TempDir()
	main, worktree = filepath.Join(root, "main"), filepath.Join(root, "feature")
	runGitClean(t, root, "init", "-b", "main", main)
	mustWriteFile(t, filepath.Join(main, ".gitignore"), ".arboveil/\n.env\n")
	mustWriteFile(t, filepath.Join(main, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "execshop"
[proxy]
port = %d
[deps]
strategy = "none"
[env]
files = [".env"]
[services.api]
cmd = "node server.js"
cwd = "services/api"
route = "/"
env = { API_MODE = "test-${PORT}" }
`, pickFreePort(t)))
	mustWriteFile(t, filepath.Join(main, "tree.js"), spawnTreeJS)
	mustWriteFile(t, filepath.Join(main, "services", "api", "keep"), "")
	mustWriteFile(t, filepath.Join(main, "web", "keep"), "")
	runGitClean(t, main, "add", ".")
	runGitClean(t, main, "commit", "-m", "init")
	runGitClean(t, main, "worktree", "add", "-b", "feature", worktree)
	t.Cleanup(func() { _, _, _ = runCLI(t, bin, main, home, "daemon", "stop", "--json") })
	return bin, main, worktree, home
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(string(b)); err == nil && pid > 1 {
				t.Cleanup(func() {
					// A PID seen to exit may be someone else's by now.
					if _, gone := exited.Load(pid); gone {
						return
					}
					if p, err := os.FindProcess(pid); err == nil && supervisor.IsPIDAlive(pid) {
						_ = p.Kill()
					}
				})
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no process ID in %s", path)
	return 0
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for supervisor.IsPIDAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d survived", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	exited.Store(pid, true)
}

// exited holds the PIDs waitGone confirmed gone.
var exited sync.Map

// Task intent: grandchild trees never leak when exec times out or is killed.
func TestExecStopsGrandchildren(t *testing.T) {
	bin, _, worktree, home := execRepo(t)

	pidFile := filepath.Join(t.TempDir(), "timeout.pid")
	started := time.Now()
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "5s", "--", "node", "tree.js", pidFile)
	var doc struct {
		Code     string `json:"code"`
		ExitCode int    `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 124 || doc.ExitCode != 124 || doc.Code != "EXEC_TIMEOUT" {
		t.Fatalf("timeout: exit %d, %v\n%s\n%s", code, err, out, errOut)
	}
	if took := time.Since(started); took > 30*time.Second {
		t.Fatalf("timeout took %s", took)
	}
	waitGone(t, readPID(t, pidFile))

	pidFile = filepath.Join(t.TempDir(), "detached.pid")
	if code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "5s", "--", "node", "tree.js", pidFile, "detached"); code != 124 {
		t.Fatalf("detached: exit %d\n%s\n%s", code, out, errOut)
	}
	waitGone(t, readPID(t, pidFile))

	// A harness that gives up kills exec itself, which then runs no cleanup.
	pidFile = filepath.Join(t.TempDir(), "killed.pid")
	cmd := exec.Command(bin, "--cwd", worktree, "--home", home, "exec", "--", "node", "tree.js", pidFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := readPID(t, pidFile)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waitGone(t, pid)
}

// Captain's choice on the careful review: cancelling exec keeps only verified
// independent services, which here is a daemon arboveil itself started.
func TestExecTimeoutSparesOwnDaemon(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	nested := t.TempDir()
	t.Cleanup(func() { _, _, _ = runCLI(t, bin, main, nested, "daemon", "stop", "--json") })
	script := `const { spawnSync } = require("node:child_process");
const r = spawnSync(process.argv[1], ["--home", process.argv[2], "daemon", "start", "--json"], { stdio: "ignore", env: { ...process.env, ARBOVEIL_PROXY_PORT: process.argv[3] } });
require("fs").writeFileSync(process.argv[4], String(r.status));
setInterval(() => {}, 1000);`
	status := filepath.Join(t.TempDir(), "status")
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "20s", "--", "node", "-e", script, bin, nested, strconv.Itoa(pickFreePort(t)), status)
	if got, err := os.ReadFile(status); code != 124 || string(got) != "0" {
		t.Fatalf("nested daemon start: exit %d, status %q %v\n%s\n%s", code, got, err, out, errOut)
	}
	meta, err := daemon.ReadMeta(nested)
	if err != nil {
		t.Fatal(err)
	}
	if !supervisor.IsPIDAlive(meta.PID) {
		t.Fatal("the daemon started inside the timed-out command was stopped")
	}
}

// Task intent: a harness can rely on NOT_HYDRATED, on flags never swallowing
// --no-hydrate, and on a failed launch never repeating its arguments.
func TestExecRefusesDriftAndKeepsArgumentsPrivate(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	exec := func(args ...string) (int, string) {
		t.Helper()
		code, out, errOut := runCLI(t, bin, worktree, home, append([]string{"exec"}, args...)...)
		return code, out + errOut
	}
	ok := []string{"--no-hydrate", "--json", "--", "node", "-e", "0"}
	refused := func(why string) {
		t.Helper()
		if code, out := exec(ok...); code != 1 || !strings.Contains(out, `"NOT_HYDRATED"`) {
			t.Fatalf("%s: exit %d\n%s", why, code, out)
		}
	}
	hydrate := func() {
		t.Helper()
		if code, out := exec("--", "node", "-e", "0"); code != 0 {
			t.Fatalf("hydrate: exit %d\n%s", code, out)
		}
		if code, out := exec(ok...); code != 0 {
			t.Fatalf("after hydration: exit %d\n%s", code, out)
		}
	}

	if code, out := exec("--service", "--no-hydrate", "--", "node", "-e", "0"); code != 1 || !strings.Contains(out, "INVALID_FLAG") {
		t.Fatalf("--service without a name: exit %d\n%s", code, out)
	}
	refused("the rejected command hydrated")

	hydrate()
	mustWriteFile(t, filepath.Join(worktree, ".env"), "DATABASE_URL=postgres://u:p@db.example/prod\n")
	refused("changed env file")
	hydrate()
	if err := os.Remove(filepath.Join(worktree, ".arboveil", "hydrated")); err != nil {
		t.Fatal(err)
	}
	refused("replaced checkout")

	for _, mode := range [][]string{{}, {"--json"}} {
		code, out := exec(append(mode, "--", "no-such-program", "--password=hunter2")...)
		if code == 0 || !strings.Contains(out, "EXEC_FAILED") || strings.Contains(out, "hunter2") || strings.Contains(out, "continue with harness") {
			t.Fatalf("launch failure %v: exit %d\n%s", mode, code, out)
		}
	}
}

// Task intent: exact child exit codes, the caller's subdirectory, --service,
// --port, --no-hydrate and the browser profile variable.
func TestExecDirectoryFlagsAndExitCode(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	// A service that fixes PORT, which --port must still override.
	toml := filepath.Join(worktree, "arboveil.toml")
	config, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, toml, strings.Replace(string(config), `env = { `, `env = { PORT = "9", `, 1))
	mustWriteFile(t, filepath.Join(filepath.Dir(worktree), "main", "arboveil.toml"), strings.Replace(string(config), `env = { `, `env = { PORT = "9", `, 1))
	probe := []string{"node", "-e", "console.log(JSON.stringify({cwd: process.cwd(), port: process.env.PORT || '', service: process.env.ARBOVEIL_SERVICE || '', mode: process.env.API_MODE || '', profile: process.env.ARBOVEIL_BROWSER_PROFILE_DIR || '', worktree: process.env.ARBOVEIL_WORKTREE || ''}))"}
	type seen struct {
		Cwd, Port, Service, Mode, Profile, Worktree string
	}
	run := func(dir string, flags ...string) seen {
		t.Helper()
		args := append(append(append([]string{"exec"}, flags...), "--"), probe...)
		code, out, errOut := runCLI(t, bin, dir, home, args...)
		var got seen
		if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil {
			t.Fatalf("exec %v: exit %d, %v\n%s\n%s", flags, code, err, out, errOut)
		}
		return got
	}
	same := func(a, b string) bool {
		ai, errA := os.Stat(a)
		bi, errB := os.Stat(b)
		return errA == nil && errB == nil && os.SameFile(ai, bi)
	}

	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--no-hydrate", "--json", "--", "node", "-e", "0")
	if code != 1 || !strings.Contains(out, `"NOT_HYDRATED"`) {
		t.Fatalf("--no-hydrate before hydration: exit %d\n%s\n%s", code, out, errOut)
	}

	got := run(filepath.Join(worktree, "web"))
	if !same(got.Cwd, filepath.Join(worktree, "web")) || !strings.HasPrefix(got.Worktree, "feature") || !same(got.Profile, filepath.Join(worktree, ".arboveil", "browser-profile")) {
		t.Fatalf("subdirectory: %+v", got)
	}
	reused := run(filepath.Join(worktree, "web"), "--no-hydrate")
	if reused != got {
		t.Fatalf("--no-hydrate environment differs: %+v, hydrated %+v", reused, got)
	}

	got = run(filepath.Join(worktree, "web"), "--service", "api", "--port")
	if !same(got.Cwd, filepath.Join(worktree, "services", "api")) || got.Service != "api" {
		t.Fatalf("--service: %+v", got)
	}
	if n, err := strconv.Atoi(got.Port); err != nil || n <= 9 || got.Mode != "test-"+got.Port {
		t.Fatalf("--port: %+v", got)
	}

	code, out, errOut = runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", "process.exit(7)")
	if code != 7 || strings.Contains(errOut, "error [") {
		t.Fatalf("exit code: %d\n%s\n%s", code, out, errOut)
	}
}

// Task intent: JSON output keeps at most 32 KiB per stream, head and tail, and
// reports truncation and total bytes; --full-output opts out.
func TestExecBoundsJSONOutput(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	script := "process.stdout.write('HEAD' + 'o'.repeat(200000) + 'TAIL'); process.stderr.write('e'.repeat(100))"
	type result struct {
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		OutCut     bool   `json:"stdout_truncated"`
		ErrCut     bool   `json:"stderr_truncated"`
		OutTotal   int    `json:"stdout_total_bytes"`
		ErrorTotal int    `json:"stderr_total_bytes"`
	}
	run := func(flags ...string) result {
		t.Helper()
		args := append(append([]string{"exec", "--json"}, flags...), "--", "node", "-e", script)
		code, out, errOut := runCLI(t, bin, worktree, home, args...)
		var got result
		if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil {
			t.Fatalf("exec %v: exit %d, %v\n%s", flags, code, err, errOut)
		}
		return got
	}

	const marker = "\n[... output truncated ...]\n"
	got := run()
	head, tail, found := strings.Cut(got.Stdout, marker)
	if !found || len(head)+len(tail) != 32768 || !strings.HasPrefix(head, "HEAD") || !strings.HasSuffix(tail, "TAIL") {
		t.Fatalf("default cap kept %d+%d bytes", len(head), len(tail))
	}
	if !got.OutCut || got.OutTotal != 200008 || got.ErrCut || got.ErrorTotal != 100 || got.Stderr != strings.Repeat("e", 100) {
		t.Fatalf("metadata: cut %v/%v, total %d/%d", got.OutCut, got.ErrCut, got.OutTotal, got.ErrorTotal)
	}
	if got := run("--max-output-bytes", "10"); got.Stdout != "HEADo"+marker+"oTAIL" || got.Stderr != "eeeee"+marker+"eeeee" || !got.ErrCut {
		t.Fatalf("--max-output-bytes: %q, stderr %q, cut %v", got.Stdout, got.Stderr, got.ErrCut)
	}
	if got := run("--full-output"); len(got.Stdout) != 200008 || got.OutCut {
		t.Fatalf("--full-output: %d bytes, cut %v", len(got.Stdout), got.OutCut)
	}
}
