package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// A tree like a test runner's: the command starts a grandchild that records its
// PID and never exits, holding the inherited output open. "detached" gives the
// grandchild a session of its own, as browsers and servers often have, and
// "cleared" gives it none of the environment too. "stubborn" makes both ignore
// the first signal. "catch" records a SIGINT that reaches the command and exits.
const spawnTreeJS = `
const { spawn } = require("node:child_process");
const [pidFile, mode = ""] = process.argv.slice(2);
const ignore = mode === "stubborn" ? "process.on('SIGTERM', () => {}); process.on('SIGINT', () => {});" : "";
eval(ignore);
if (mode === "catch") process.on("SIGINT", () => { require("fs").writeFileSync(pidFile + ".sigint", ""); process.exit(0); });
const own = mode !== "" && mode !== "stubborn" && mode !== "catch";
const cleared = mode === "cleared" || mode === "orphaned";
const record = "require('fs').writeFileSync(process.argv[1], String(process.pid));";
let run = ["-e", ignore + record + "setInterval(() => {}, 1000)", pidFile];
// "orphaned" starts the worker through a parent that ends at once, and the
// worker names itself only once that parent is gone.
if (mode === "orphaned") {
  const worker = "const p = process.ppid; setInterval(() => { if (process.ppid !== p) { " + record + " } }, 50)";
  run = ["-e", "require('child_process').spawn(process.execPath, ['-e', " + JSON.stringify(worker) + ", process.argv[1]], { stdio: 'ignore', detached: true, env: {} }).unref(); setTimeout(() => {}, 500)", pidFile];
}
spawn(process.execPath, run, { stdio: own ? "ignore" : "inherit", detached: own, env: cleared ? {} : process.env }).unref();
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

// awaitPID takes ownership of the process named in path as soon as it is named,
// while it runs: afterwards its number could be another's. Call it before what
// starts the process, and the result once that has run.
func awaitPID(t *testing.T, path string) func() int {
	t.Helper()
	found := make(chan int, 1)
	go func() {
		for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			b, err := os.ReadFile(path)
			if pid, bad := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && bad == nil && pid > 1 {
				cleanUp(t, pid)
				found <- pid
				return
			}
		}
		found <- 0
	}()
	return func() int {
		t.Helper()
		pid := <-found
		if pid == 0 {
			t.Fatalf("no process ID in %s", path)
		}
		return pid
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	return awaitPID(t, path)()
}

// cleanUp kills pid after the test only while it is still the process seen
// now: a handle holds it on Windows and Linux, its start time on macOS.
func cleanUp(t *testing.T, pid int) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	identity := supervisor.ProcessIdentity(pid)
	// Only Windows keeps no identity: elsewhere an empty one proves nothing.
	if identity == "" && runtime.GOOS != "windows" {
		return
	}
	t.Cleanup(func() {
		if supervisor.ProcessIdentity(pid) == identity {
			_ = p.Kill()
		}
	})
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
	grand := awaitPID(t, pidFile)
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
	waitGone(t, grand())

	for _, mode := range []string{"detached", "cleared"} {
		pidFile = filepath.Join(t.TempDir(), mode+".pid")
		grand = awaitPID(t, pidFile)
		if code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "5s", "--", "node", "tree.js", pidFile, mode); code != 124 {
			t.Fatalf("%s: exit %d\n%s\n%s", mode, code, out, errOut)
		}
		waitGone(t, grand())
	}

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

// Task intent: cancelling exec stops its workers and keeps a daemon that
// arboveil itself started, in the same tree.
func TestExecTimeoutSparesOwnDaemon(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	nested := t.TempDir()
	t.Cleanup(func() { _, _, _ = runCLI(t, bin, main, nested, "daemon", "stop", "--json") })
	// Windows reads a variable by any casing, so a wrapper may have set it so.
	declared := "ARBOVEIL_DAEMON_DETACHED"
	if runtime.GOOS == "windows" {
		declared = strings.ToLower(declared)
	}
	t.Setenv(declared, "1")
	// A --foreground daemon is not one launched on its own, whatever its
	// environment says: not as the command, nor run by a wrapper. The daemon is
	// detached so that ending node does not by itself end it.
	wrapper := []string{"node", "-e", "require('child_process').spawnSync(process.argv[1], process.argv.slice(2), {stdio: 'ignore', detached: true})"}
	for _, launch := range [][]string{nil, wrapper} {
		other := t.TempDir()
		t.Cleanup(func() { _, _, _ = runCLI(t, bin, main, other, "daemon", "stop", "--json") })
		args := append([]string{"--cwd", worktree, "--home", home, "exec", "--json", "--timeout", "8s", "--"}, launch...)
		timed := exec.Command(bin, append(args, bin, "--home", other, "daemon", "--foreground", "--proxy-port", strconv.Itoa(pickFreePort(t)))...)
		if err := timed.Start(); err != nil {
			t.Fatal(err)
		}
		// Read while it runs: a daemon that is asked to stop removes its record.
		foreground, err := daemon.ReadMeta(other)
		for deadline := time.Now().Add(8 * time.Second); err != nil && time.Now().Before(deadline); foreground, err = daemon.ReadMeta(other) {
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		var exit *exec.ExitError
		if err := timed.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 124 {
			t.Fatalf("foreground daemon: %v, want exit 124", err)
		}
		waitGone(t, foreground.PID)
	}
	script := `const { spawnSync } = require("node:child_process");
const r = spawnSync(process.argv[1], ["--home", process.argv[2], "daemon", "start", "--json"], { stdio: "ignore", env: { ...process.env, ARBOVEIL_PROXY_PORT: process.argv[3] } });
require("fs").writeFileSync(process.argv[4], String(r.status));
require("child_process").spawn(process.execPath, ["-e", "require('fs').writeFileSync(process.argv[1], String(process.pid)); setInterval(() => {}, 1000)", process.argv[5]], { stdio: "ignore", detached: true }).unref();
setInterval(() => {}, 1000);`
	status, worker := filepath.Join(t.TempDir(), "status"), filepath.Join(t.TempDir(), "worker.pid")
	started := awaitPID(t, worker)
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--json", "--timeout", "20s", "--", "node", "-e", script, bin, nested, strconv.Itoa(pickFreePort(t)), status, worker)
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
	waitGone(t, started())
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
	if _, err := daemon.ReadMeta(home); err == nil {
		t.Fatal("--no-hydrate started a daemon that could have nothing to reuse")
	}

	hydrate()
	mustWriteFile(t, filepath.Join(worktree, ".env"), "DATABASE_URL=postgres://u:p@db.example/prod\n")
	refused("changed env file")
	hydrate()
	// A worktree created again with the same files has a new .git file.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(worktree, ".git"), later, later); err != nil {
		t.Fatal(err)
	}
	refused("replaced checkout")
	hydrate()
	toml := filepath.Join(worktree, "arboveil.toml")
	settings, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(settings)+"[guard]\nstorage_isolate = true\n")
	}
	refused("changed guard settings")

	// A hook's edit after the env files were isolated is not what was checked.
	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(settings)+"[hooks]\npost_hydrate = [\"node hook.js\"]\n")
	}
	mustWriteFile(t, filepath.Join(worktree, "hook.js"), "require('fs').appendFileSync('.env', 'HOOKED=1\\n')")
	if code, out := exec("--", "node", "-e", "0"); code != 0 {
		t.Fatalf("hydrate with hook: exit %d\n%s", code, out)
	}
	refused("env file edited by a hook")

	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(settings))
	}
	// The database file verified at hydration is the only one reused.
	seed := filepath.ToSlash(filepath.Join(t.TempDir(), "seed.sqlite"))
	mustWriteFile(t, seed, "")
	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(settings)+fmt.Sprintf("[database]\nmode = \"sqlite-backup\"\ngolden_path = %q\n", seed))
	}
	hydrate()
	code, out, errOut := runCLI(t, bin, worktree, home, "hydrate", "--json")
	var hydrated struct {
		Database struct {
			Path string `json:"db_path"`
		} `json:"database"`
	}
	if err := json.Unmarshal([]byte(out), &hydrated); code != 0 || err != nil || hydrated.Database.Path == "" {
		t.Fatalf("database path: exit %d, %v\n%s\n%s", code, err, out, errOut)
	}
	database := hydrated.Database.Path
	if err := os.Rename(database, database+".away"); err != nil {
		t.Fatal(err)
	}
	refused("removed database")
	hydrate()
	if err := os.Rename(database, database+".again"); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, database, "")
	refused("replaced database")

	// Nor is one that a hook removed before hydration finished.
	current, err := os.ReadFile(toml)
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(current)+"[hooks]\npost_hydrate = [\"node drop.js\"]\n")
	}
	mustWriteFile(t, filepath.Join(worktree, "drop.js"), fmt.Sprintf("require('fs').rmSync(%q, { force: true })", database))
	if code, out := exec("--", "node", "-e", "0"); code != 0 {
		t.Fatalf("hydrate with a hook removing the database: exit %d\n%s", code, out)
	}
	refused("database removed by a hook")
	for _, root := range []string{worktree, filepath.Join(filepath.Dir(worktree), "main")} {
		mustWriteFile(t, filepath.Join(root, "arboveil.toml"), string(current))
	}

	hydrate()
	if code, out, errOut := runCLI(t, bin, worktree, home, "daemon", "stop", "--json"); code != 0 {
		t.Fatalf("daemon stop: %s\n%s", out, errOut)
	}
	refused("restarted daemon")

	for _, mode := range [][]string{{}, {"--json"}} {
		code, out := exec(append(mode, "--", "no-such-program", "--password=hunter2")...)
		if code == 0 || !strings.Contains(out, "EXEC_FAILED") || strings.Contains(out, "hunter2") || strings.Contains(out, "continue with harness") {
			t.Fatalf("launch failure %v: exit %d\n%s", mode, code, out)
		}
	}
}

// Task intent: exec against a daemon left running from before an upgrade runs
// nothing that daemon could not isolate, stop or confirm as hydrated, and keeps
// the browser profile variable its answer may not carry.
func TestExecAgainstAnOlderDaemon(t *testing.T) {
	bin, _, worktree, home := execRepo(t)
	if code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", "0"); code != 0 {
		t.Fatalf("hydrate: exit %d\n%s\n%s", code, out, errOut)
	}
	raw, err := os.ReadFile(daemon.MetaPath(home))
	if err != nil {
		t.Fatal(err)
	}
	var meta daemon.Meta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	// Cleanups run last first: the daemon is stopped through its own address.
	t.Cleanup(func() { _ = os.WriteFile(daemon.MetaPath(home), raw, 0o600) })
	forward := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: meta.ControlAddr})
	forward.FlushInterval = -1
	// A daemon from before the variable names the profile only beside the environment.
	noProfileVariable := false
	forward.ModifyResponse = func(resp *http.Response) error {
		if !noProfileVariable || resp.Request.URL.Path != "/hydrate" {
			return nil
		}
		var answer map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			return err
		}
		env, _ := answer["merged_env"].(map[string]any)
		delete(env, "ARBOVEIL_BROWSER_PROFILE_DIR")
		b, err := json.Marshal(answer)
		resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
		return err
	}

	stopsTrees := runtime.GOOS == "windows"
	for _, tc := range []struct {
		name, missing string
		protocol      int
		flags         []string
		refusal       string
	}{
		{"before Redis isolation", "", 0, nil, "DAEMON_OUTDATED"},
		{"cannot stop a tree", "/exec/guard", meta.Protocol, nil, "DAEMON_OUTDATED"},
		{"cannot confirm a hydration", "/hydrate/env", meta.Protocol, []string{"--no-hydrate"}, "NOT_HYDRATED"},
		{"names no profile variable", "", meta.Protocol, nil, ""},
	} {
		older := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == tc.missing {
				http.NotFound(w, r)
				return
			}
			forward.ServeHTTP(w, r)
		}))
		changed := meta
		changed.ControlAddr, changed.Protocol = strings.TrimPrefix(older.URL, "http://"), tc.protocol
		b, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, daemon.MetaPath(home), string(b))
		marker := filepath.Join(worktree, "ran")
		_ = os.Remove(marker)
		noProfileVariable = tc.name == "names no profile variable"
		args := append(append([]string{"exec", "--json"}, tc.flags...), "--", "node", "-e", "require('fs').writeFileSync('ran', process.env.ARBOVEIL_BROWSER_PROFILE_DIR || '')")
		code, out, errOut := runCLI(t, bin, worktree, home, args...)
		older.CloseClientConnections()
		older.Close()
		profile, statErr := os.ReadFile(marker)
		// Windows stops a tree by its job, so it asks nothing of the daemon.
		if noProfileVariable {
			if want := filepath.Join(".arboveil", "browser-profile"); code != 0 || !strings.HasSuffix(string(profile), want) {
				t.Errorf("%s: exit %d, profile %q\n%s\n%s", tc.name, code, profile, out, errOut)
			}
		} else if tc.missing == "/exec/guard" && stopsTrees {
			if code != 0 || statErr != nil {
				t.Errorf("%s: exit %d, %v\n%s\n%s", tc.name, code, statErr, out, errOut)
			}
		} else if code != 1 || !strings.Contains(out, `"`+tc.refusal+`"`) || !strings.Contains(out, `"fallback_safe": false`) || !os.IsNotExist(statErr) {
			t.Errorf("%s: exit %d, command ran: %v\n%s\n%s", tc.name, code, statErr == nil, out, errOut)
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

	// A spelling of the profile variable that differs only in case is another one
	// everywhere but Windows.
	t.Setenv("arboveil_browser_profile_dir", "elsewhere")
	for range 5 {
		if got = run(filepath.Join(worktree, "web")); !same(got.Profile, filepath.Join(worktree, ".arboveil", "browser-profile")) {
			t.Fatalf("a differently cased caller variable won: %+v", got)
		}
	}
	// Seconds too large to hold would wrap to a short or a negative timeout.
	for _, seconds := range []string{"18446744074", "-18446744073"} {
		code, out, errOut = runCLI(t, bin, worktree, home, "exec", "--timeout", seconds, "--", "node", "-e", "0")
		if code != 1 || !strings.Contains(out+errOut, "INVALID_FLAG") {
			t.Fatalf("--timeout %s: exit %d\n%s\n%s", seconds, code, out, errOut)
		}
	}

	for _, flags := range [][]string{{"--full-output=false"}, {"--port=false"}, {"--no-hydrate=false"}, {"--full-output", "--max-output-bytes", "10"}, {"--max-output-bytes=10", "--full-output"}} {
		code, out, errOut = runCLI(t, bin, worktree, home, append(append([]string{"exec"}, flags...), "--", "node", "-e", "0")...)
		if code != 1 || !strings.Contains(out+errOut, "INVALID_FLAG") {
			t.Fatalf("%v: exit %d\n%s\n%s", flags, code, out, errOut)
		}
	}
	code, out, errOut = runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", "process.exit(7)")
	if code != 7 || strings.Contains(errOut, "error [") {
		t.Fatalf("exit code: %d\n%s\n%s", code, out, errOut)
	}
}

// Task intent: JSON output keeps at most 32 KiB per stream, head and tail, and
// reports truncation and total bytes; --full-output opts out.
func TestExecBoundsJSONOutput(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	script := "process.stdout.write('HEAD' + 'o'.repeat(200000) + 'TAIL'); process.stderr.write('e'.repeat(100))"
	type result struct {
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		OutCut     bool   `json:"stdout_truncated"`
		ErrCut     bool   `json:"stderr_truncated"`
		OutTotal   int    `json:"stdout_total_bytes"`
		ErrorTotal int    `json:"stderr_total_bytes"`
	}
	schemas := loadAllSchemas(t)
	run := func(flags ...string) result {
		t.Helper()
		args := append(append([]string{"exec", "--json"}, flags...), "--", "node", "-e", script)
		code, out, errOut := runCLI(t, bin, worktree, home, args...)
		var got result
		if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil {
			t.Fatalf("exec %v: exit %d, %v\n%s", flags, code, err, errOut)
		}
		validateAgainstSchema(t, schemas, nil, "exec.schema.json", out)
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

	// Secrets that read like part of the mask and like one of the output's keys.
	// The worktree's .env is generated from the main checkout's.
	mustWriteFile(t, filepath.Join(main, ".env"), "API_SECRET=REDA\nAPI_TOKEN=stdout\n")
	script = "process.stdout.write('REDA')"
	if got := run("--max-output-bytes", "10"); got.Stdout != "[REDACTED]" || got.OutCut || got.OutTotal != 4 {
		t.Fatalf("masked twice: %q, cut %v, total %d", got.Stdout, got.OutCut, got.OutTotal)
	}
}

// Task intent (verified shadows): exec --service refuses a service's own shadow address, which was
// never checked and which Prisma would empty.
func TestExecServiceCannotRedirectShadow(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	for _, root := range []string{main, worktree} {
		toml := filepath.Join(root, "arboveil.toml")
		b, err := os.ReadFile(toml)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, toml, strings.Replace(string(b), `env = { `, `env = { SHADOW_DATABASE_URL = "file:./shared.db", `, 1)+"[database]\nmode = \"sqlite-backup\"\ngolden_path = \"dev.db\"\n")
	}
	mustWriteFile(t, filepath.Join(main, "dev.db"), "")
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--service", "api", "--json", "--", "node", "-e", "require('fs').writeFileSync('ran', '')")
	if code != 1 || !strings.Contains(out, `"SHADOW_DB_UNVERIFIED"`) || !strings.Contains(out, `"fallback_safe": false`) {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(worktree, "services", "api", "ran")); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}

// Task intent: exec gets the internal URL of each running service of its own
// worktree's stack, also for --service's environment, and no other.
func TestExecGetsRunningServicesInternalURLs(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	for _, root := range []string{main, worktree} {
		toml := filepath.Join(root, "arboveil.toml")
		config, err := os.ReadFile(toml)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, toml, strings.Replace(string(config), `env = { `, `ready = "regex:ready"
env = { SIBLING = "${ARBOVEIL_INTERNAL_URL_API}", `, 1))
	}
	mustWriteFile(t, filepath.Join(worktree, "services", "api", "server.js"), `require('http').createServer((q, s) => {
  s.end('from api', () => q.url === '/exit' && process.exit(0));
}).listen(+process.env.PORT, '127.0.0.1', () => console.log('ready'));`)
	// What a shell inside another worktree's service would pass on.
	t.Setenv("ARBOVEIL_INTERNAL_URL_API", "http://127.0.0.1:1")
	t.Setenv("ARBOVEIL_INTERNAL_URL_ELSEWHERE", "http://127.0.0.1:1")

	// Prints what it was told and what the URL it was given answers.
	const probe = `const e = process.env, url = e.ARBOVEIL_INTERNAL_URL_API;
const seen = body => console.log(JSON.stringify([url || '', e.ARBOVEIL_INTERNAL_URL_ELSEWHERE || '', e.SIBLING || '', body]));
url ? fetch(url + (process.argv[1] || '')).then(r => r.text()).then(seen) : seen('');`
	run := func(want []string, args ...string) {
		t.Helper()
		code, out, errOut := runCLI(t, bin, worktree, home, append([]string{"exec"}, args...)...)
		var got []string
		if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || !slices.Equal(got, want) {
			t.Errorf("exec %v: exit %d, got %q, want %q (%v)\n%s", args, code, got, want, err, errOut)
		}
	}
	none := []string{"", "", "", ""}
	run(none, "--", "node", "-e", probe)

	code, out, errOut := runCLI(t, bin, worktree, home, "up", "--json")
	var up struct {
		Services []struct{ Port int }
	}
	if err := json.Unmarshal([]byte(out), &up); code != 0 || err != nil || len(up.Services) != 1 {
		t.Fatalf("up: exit %d, %v\n%s\n%s", code, err, out, errOut)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d", up.Services[0].Port)
	run([]string{url, "", "", "from api"}, "--", "node", "-e", probe)
	run([]string{url, "", url, "from api"}, "--service", "api", "--", "node", "-e", probe)
	run([]string{url, "", "", "from api"}, "--no-hydrate", "--", "node", "-e", probe)

	// A service that has exited listens nowhere, though its stack is still up.
	run([]string{url, "", "", "from api"}, "--", "node", "-e", probe, "/exit")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, told, _ := runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", "console.log(process.env.ARBOVEIL_INTERNAL_URL_API || 'none')")
		if strings.TrimSpace(told) == "none" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("an exited service's URL is still given: %s", told)
		}
	}
}

// Task intent: calls to an internal URL never reach the proxy, so the exec
// command itself must hold its worktree's preview awake, and only while it runs.
func TestExecKeepsPreviewAwakeWhileItRuns(t *testing.T) {
	bin, main, worktree, home := execRepo(t)
	for _, root := range []string{main, worktree} {
		toml := filepath.Join(root, "arboveil.toml")
		config, err := os.ReadFile(toml)
		if err != nil {
			t.Fatal(err)
		}
		// Above [services], where idle_sleep is a top-level key.
		mustWriteFile(t, toml, "idle_sleep = \"1s\"\n"+strings.Replace(string(config), `env = { `, `ready = "regex:ready"
env = { `, 1))
	}
	mustWriteFile(t, filepath.Join(worktree, "services", "api", "server.js"), `require('http').createServer((q, s) => s.end('from api'))
.listen(+process.env.PORT, '127.0.0.1', () => console.log('ready'));`)
	if code, out, errOut := runCLI(t, bin, worktree, home, "up", "--json"); code != 0 {
		t.Fatalf("up: exit %d\n%s\n%s", code, out, errOut)
	}

	// Several idle windows pass between the command's start and its call.
	const late = `setTimeout(() => fetch(process.env.ARBOVEIL_INTERNAL_URL_API)
.then(r => r.text()).then(console.log, e => console.log('unreachable: ' + e.cause.code)), 4000)`
	code, out, errOut := runCLI(t, bin, worktree, home, "exec", "--", "node", "-e", late)
	if code != 0 || strings.TrimSpace(out) != "from api" {
		t.Fatalf("a call after idle_sleep: exit %d, %q\n%s", code, out, errOut)
	}

	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// status asks the daemon without holding the preview, as exec would.
		_, status, _ := runCLI(t, bin, worktree, home, "status", "--json")
		if strings.Contains(status, `"sleeping"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the preview did not sleep after the command ended:\n%s", status)
		}
	}
}
