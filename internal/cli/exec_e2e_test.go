package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// A tree like a test runner's: the command starts a grandchild that records its
// PID and never exits, holding the inherited output open.
const spawnTreeJS = `
const { spawn } = require("node:child_process");
spawn(process.execPath, ["-e", "require('fs').writeFileSync(process.argv[1], String(process.pid)); setInterval(() => {}, 1000)", process.argv[2]], { stdio: "inherit" });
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
	mustWriteFile(t, filepath.Join(main, ".gitignore"), ".arboveil/\n")
	mustWriteFile(t, filepath.Join(main, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "execshop"
[proxy]
port = %d
[deps]
strategy = "none"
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
			if pid, err := strconv.Atoi(string(b)); err == nil {
				t.Cleanup(func() {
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
}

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

// Task intent: exact child exit codes, the caller's subdirectory, --service,
// --port, --no-hydrate and the browser profile variable.
func TestExecDirectoryFlagsAndExitCode(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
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
	if n, err := strconv.Atoi(got.Port); err != nil || n <= 0 || got.Mode != "test-"+got.Port {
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
	if got := run("--max-output-bytes", "10"); got.Stdout != "HEADo"+marker+"oTAIL" || !got.ErrCut {
		t.Fatalf("--max-output-bytes: %q, stderr cut %v", got.Stdout, got.ErrCut)
	}
	if got := run("--full-output"); len(got.Stdout) != 200008 || got.OutCut {
		t.Fatalf("--full-output: %d bytes, cut %v", len(got.Stdout), got.OutCut)
	}
}
