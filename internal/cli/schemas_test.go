package cli_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/deps"
	"github.com/santhosh-tekuri/jsonschema/v6"
	_ "modernc.org/sqlite"
)

var expectedSchemaFiles = []string{
	"bypass.schema.json",
	"clean.schema.json",
	"daemon-start.schema.json",
	"daemon-status.schema.json",
	"daemon-stop.schema.json",
	"db-reset.schema.json",
	"doctor.schema.json",
	"down.schema.json",
	"error.schema.json",
	"exec.schema.json",
	"gc.schema.json",
	"hook.schema.json",
	"hydrate.schema.json",
	"inbox.schema.json",
	"init.schema.json",
	"inspect.schema.json",
	"integrate.schema.json",
	"logs.schema.json",
	"ls.schema.json",
	"skill.schema.json",
	"status.schema.json",
	"trace.schema.json",
	"up.schema.json",
	"version.schema.json",
	"wt-new.schema.json",
	"wt-rm.schema.json",
}

func loadAllSchemas(t *testing.T) map[string]*jsonschema.Schema {
	t.Helper()
	schemasDir := filepath.Join("..", "..", "docs", "schemas")
	entries, err := os.ReadDir(schemasDir)
	if err != nil {
		t.Fatalf("failed to read docs/schemas: %v", err)
	}

	var found []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".schema.json") {
			found = append(found, e.Name())
		}
	}
	sort.Strings(found)
	want := append([]string(nil), expectedSchemaFiles...)
	sort.Strings(want)

	if len(found) != len(want) {
		t.Fatalf("schema file count mismatch: got %d (%v), want %d (%v)", len(found), found, len(want), want)
	}
	for i := range want {
		if found[i] != want[i] {
			t.Fatalf("schema file mismatch at index %d: got %q, want %q", i, found[i], want[i])
		}
	}

	compiled := make(map[string]*jsonschema.Schema, len(found))
	for _, name := range found {
		fullPath := filepath.Join(schemasDir, name)
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var meta struct {
			Schema string `json:"$schema"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatalf("unmarshal %s: %v", name, err)
		}
		if meta.Schema != "https://json-schema.org/draft/2020-12/schema" {
			t.Fatalf("%s has $schema=%q, want Draft 2020-12", name, meta.Schema)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("jsonschema.UnmarshalJSON %s: %v", name, err)
		}
		c := jsonschema.NewCompiler()
		uri := "schema:///" + name
		if err := c.AddResource(uri, doc); err != nil {
			t.Fatalf("AddResource %s: %v", name, err)
		}
		sch, err := c.Compile(uri)
		if err != nil {
			t.Fatalf("Compile %s: %v", name, err)
		}
		compiled[name] = sch
	}
	return compiled
}

func validateAgainstSchema(t *testing.T, schemas map[string]*jsonschema.Schema, seen map[string]bool, schemaName, rawStdout string) {
	t.Helper()
	sch, ok := schemas[schemaName]
	if !ok {
		t.Fatalf("unknown schema %q", schemaName)
	}
	inst, err := jsonschema.UnmarshalJSON(strings.NewReader(rawStdout))
	if err != nil {
		t.Fatalf("%s: stdout is not valid JSON: %v\nstdout:\n%s", schemaName, err, rawStdout)
	}
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("%s: schema validation failed: %v\nstdout:\n%s", schemaName, err, rawStdout)
	}
	if seen != nil {
		seen[schemaName] = true
	}
}

func TestSchemasRejectMalformedPayloads(t *testing.T) {
	schemas := loadAllSchemas(t)

	cases := []struct {
		schema  string
		payload string
	}{
		{"version.schema.json", `{"ok":true,"version":"0.1.0","goos":"linux"}`},
		{"version.schema.json", `{"ok":true,"version":"0.1.0","goos":"linux","goarch":"amd64","extra":true}`},
		{"error.schema.json", `{"ok":true,"code":"ERR","reason":"bad","fix_command":"fix"}`},
		{"error.schema.json", `{"ok":false,"code":"ERR","reason":"bad"}`},
		{"error.schema.json", `{"ok":false,"code":"ERR","reason":"bad","fix_command":"fix","unexpected":1}`},
		{"exec.schema.json", `{"ok":true,"exit_code":1,"worktree":"wt","origin":"http://x","stdout":"","stderr":"","stdout_truncated":false,"stderr_truncated":false,"stdout_total_bytes":0,"stderr_total_bytes":0}`},
		{"exec.schema.json", `{"ok":false,"exit_code":1,"worktree":"wt","origin":"http://x","stdout":"","stderr":"","stdout_truncated":false,"stderr_truncated":false,"stdout_total_bytes":0,"stderr_total_bytes":0}`},
		{"daemon-start.schema.json", `{"ok":true,"running":true,"pid":0,"proxy_port":1355}`},
		{"daemon-status.schema.json", `{"ok":true,"running":true}`},
		{"daemon-status.schema.json", `{"ok":true,"running":false,"health":{}}`},
		{"hook.schema.json", `{"ok":true,"skipped":true,"event":"session-start","reason":"skip","origin":"http://x"}`},
		{"inbox.schema.json", `{"ok":true,"worktree":"wt","cleared":true,"count":0}`},
		{"status.schema.json", `{"ok":true,"daemon_pid":1}`},
	}

	for _, tc := range cases {
		inst, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.payload))
		if err != nil {
			t.Fatalf("unmarshal test payload for %s: %v", tc.schema, err)
		}
		if err := schemas[tc.schema].Validate(inst); err == nil {
			t.Fatalf("expected %s to reject malformed payload %s, but validation succeeded", tc.schema, tc.payload)
		}
	}
}

func TestSchemasCompileAndValidateAllOutputs(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}

	schemas := loadAllSchemas(t)
	seen := make(map[string]bool, len(expectedSchemaFiles))

	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	t.Cleanup(func() {
		_, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json")
		_ = deps.ClearReadOnlyTree(filepath.Join(homeDir, "deps"))
	})

	// 1. version / --version
	code, out, errOut := runCLI(t, bin, t.TempDir(), homeDir, "version", "--json")
	if code != 0 {
		t.Fatalf("version --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "version.schema.json", out)

	code, out, errOut = runCLI(t, bin, t.TempDir(), homeDir, "--version", "--json")
	if code != 0 {
		t.Fatalf("--version --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "version.schema.json", out)

	// 2. daemon status / stop / down when daemon is NOT running
	code, out, errOut = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "status", "--json")
	if code != 0 {
		t.Fatalf("daemon status (stopped) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "daemon-status.schema.json", out)

	code, out, errOut = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json")
	if code != 0 {
		t.Fatalf("daemon stop (not running) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "daemon-stop.schema.json", out)

	// 3. error envelope without details (unknown command) & doctor failing outside git repo
	nonGit := t.TempDir()
	code, out, _ = runCLI(t, bin, nonGit, homeDir, "unknown-cmd", "--json")
	if code == 0 {
		t.Fatalf("expected unknown command to fail")
	}
	validateAgainstSchema(t, schemas, seen, "error.schema.json", out)

	code, out, _ = runCLI(t, bin, nonGit, homeDir, "doctor", "--json")
	if code == 0 {
		t.Fatalf("expected doctor outside git repo to fail")
	}
	validateAgainstSchema(t, schemas, seen, "doctor.schema.json", out)

	// 4. hook skipped outside git repo
	code, out, errOut = runCLI(t, bin, nonGit, homeDir, "hook", "session-start", "--json")
	if code != 0 {
		t.Fatalf("hook skipped outside git failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hook.schema.json", out)

	// 5. Set up a real repository with node-sqlite fixture, package-lock.json, .env, and golden SQLite DB.
	repoDir := t.TempDir()
	proxyPort := pickFreePort(t)
	runGitClean(t, repoDir, "init", "-b", "main")

	fixtureServer, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "node-sqlite", "server.js"))
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repoDir, "server.js"), string(fixtureServer))
	mustWriteFile(t, filepath.Join(repoDir, "package.json"), `{"name":"schema-app","version":"1.0.0"}`)
	mustWriteFile(t, filepath.Join(repoDir, "package-lock.json"), `{"name":"schema-app","lockfileVersion":3}`)
	mustWriteFile(t, filepath.Join(repoDir, "node_modules", "sample-lib", "index.js"), "module.exports = 1;\n")
	mustWriteFile(t, filepath.Join(repoDir, ".env"), "APP_URL=http://localhost:3000\nSTRIPE_SECRET=sk_live_schema_test_999999\nCACHE_PREFIX=schapp\nDB_CONNECTION=sqlite\nDB_DATABASE=database/golden.sqlite\n")
	mustWriteFile(t, filepath.Join(repoDir, ".env.empty"), "")

	goldenPath := filepath.Join(repoDir, "database", "golden.sqlite")
	_ = os.MkdirAll(filepath.Dir(goldenPath), 0o755)
	gdb, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)", filepath.ToSlash(goldenPath)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gdb.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT); INSERT INTO notes (body) VALUES ('golden-seed');`); err != nil {
		_ = gdb.Close()
		t.Fatal(err)
	}
	_ = gdb.Close()

	runGitClean(t, repoDir, "add", "server.js", "package.json", "package-lock.json")
	runGitClean(t, repoDir, "commit", "-m", "initial")

	// inspect --json (pre-init)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "inspect", "--json")
	if code != 0 {
		t.Fatalf("inspect --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "inspect.schema.json", out)

	// init --defaults --json (and then write full test arboveil.toml)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "init", "--defaults", "--json")
	if code != 0 {
		t.Fatalf("init --defaults --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "init.schema.json", out)

	tomlCfg := fmt.Sprintf(`version = 2
project = "schapp"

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
	runGitClean(t, repoDir, "add", "arboveil.toml", ".gitignore")
	runGitClean(t, repoDir, "commit", "-m", "add arboveil config")

	// integrate --json
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "integrate", "--harnesses", "universal,claude,pi,git", "--json")
	if code != 0 {
		t.Fatalf("integrate --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "integrate.schema.json", out)
	runGitClean(t, repoDir, "add", "AGENTS.md", ".agents", ".claude", ".pi")
	runGitClean(t, repoDir, "commit", "-m", "add harness integrations")

	// doctor --json (ok: true)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "doctor.schema.json", out)

	// down --json when daemon is NOT running
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "down", "--json")
	if code != 0 {
		t.Fatalf("down --json (daemon not running) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "down.schema.json", out)

	// daemon start --json & daemon status --json (running)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "daemon", "start", "--proxy-port", fmt.Sprintf("%d", proxyPort), "--json")
	if code != 0 {
		t.Fatalf("daemon start --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "daemon-start.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "daemon", "status", "--json")
	if code != 0 {
		t.Fatalf("daemon status (running) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "daemon-status.schema.json", out)

	// 6. wt new variants: --no-hydrate, hydrated without --up, hydrated with --up
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "wt", "new", "feat/no-hydrate", "--no-hydrate", "--json")
	if code != 0 {
		t.Fatalf("wt new --no-hydrate failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "wt-new.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "wt", "new", "feat/hydrated", "--json")
	if code != 0 {
		t.Fatalf("wt new (hydrated) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "wt-new.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "wt", "new", "feat/with-up", "--up", "--json")
	if code != 0 {
		t.Fatalf("wt new --up failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "wt-new.schema.json", out)

	var wtUp struct {
		WorktreePath string `json:"worktree_path"`
		Origin       string `json:"origin"`
	}
	if err := json.Unmarshal([]byte(out), &wtUp); err != nil {
		t.Fatalf("parse wt new --up output: %v", err)
	}
	wtDir := wtUp.WorktreePath

	// 7. hydrate --json (both on linked worktree and main checkout)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hydrate", "--json")
	if code != 0 {
		t.Fatalf("hydrate --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hydrate.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "hydrate", "--json")
	if code != 0 {
		t.Fatalf("main hydrate --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hydrate.schema.json", out)

	// 8. up --json (reused=true since wt new --up already started services, and --restart for reused=false)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "up", "--json")
	if code != 0 {
		t.Fatalf("up --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "up.schema.json", out)

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "up", "--restart", "--json")
	if code != 0 {
		t.Fatalf("up --restart --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "up.schema.json", out)

	// 9. Trigger HTTP requests to populate logs, 5xx traces, and SMTP/webhook inbox messages.
	httpClient := localhostHTTPClient()
	for _, ep := range []string{"/health", "/boom", "/send-mail", "/send-webhook"} {
		resp, gerr := httpClient.Get(wtUp.Origin + ep)
		if gerr != nil {
			t.Fatalf("GET %s failed: %v", ep, gerr)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// 10. status --json
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "status", "--json")
	if code != 0 {
		t.Fatalf("status --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "status.schema.json", out)
	var statusSnap struct {
		Services  []any `json:"services"`
		Recent5xx []any `json:"recent_5xx"`
		Unread    int   `json:"inbox_unread"`
	}
	if err := json.Unmarshal([]byte(out), &statusSnap); err != nil || len(statusSnap.Services) == 0 || len(statusSnap.Recent5xx) == 0 || statusSnap.Unread != 2 {
		t.Fatalf("expected status to include running services, 5xx trace, and 2 unread inbox items, got: %s", out)
	}

	// 11. logs --json (all services & stderr-only)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "logs", "--json")
	if code != 0 {
		t.Fatalf("logs --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "logs.schema.json", out)
	var logsSnap struct {
		Lines []any `json:"lines"`
	}
	if err := json.Unmarshal([]byte(out), &logsSnap); err != nil || len(logsSnap.Lines) == 0 {
		t.Fatalf("expected non-empty log lines, got: %s", out)
	}

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "logs", "api", "--stderr", "--json")
	if code != 0 {
		t.Fatalf("logs api --stderr --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "logs.schema.json", out)

	// 12. trace --json (all & --errors)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "trace", "--json")
	if code != 0 {
		t.Fatalf("trace --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "trace.schema.json", out)

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "trace", "--errors", "--json")
	if code != 0 {
		t.Fatalf("trace --errors --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "trace.schema.json", out)
	var traceSnap struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(out), &traceSnap); err != nil || traceSnap.Count < 1 {
		t.Fatalf("expected >=1 error trace, got: %s", out)
	}

	// 13. inbox --json & inbox --clear --json
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "inbox", "--json")
	if code != 0 {
		t.Fatalf("inbox --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "inbox.schema.json", out)
	var inboxSnap struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(out), &inboxSnap); err != nil || inboxSnap.Count != 2 {
		t.Fatalf("expected 2 inbox messages (email+webhook), got: %s", out)
	}

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "inbox", "--clear", "--json")
	if code != 0 {
		t.Fatalf("inbox --clear --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "inbox.schema.json", out)

	// 14. exec --json (exit 0 and nonzero)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "exec", "--json", "--", "node", "-e", "console.log('exec-ok')")
	if code != 0 {
		t.Fatalf("exec exit 0 failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "exec.schema.json", out)

	code, out, _ = runCLI(t, bin, wtDir, homeDir, "exec", "--json", "--", "node", "-e", "console.error('exec-fail'); process.exit(4)")
	if code != 4 {
		t.Fatalf("expected exec exit 4, got %d (out=%s)", code, out)
	}
	validateAgainstSchema(t, schemas, seen, "exec.schema.json", out)

	// 15. ls --json (cached and --all --refresh)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "ls", "--json")
	if code != 0 {
		t.Fatalf("ls --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "ls.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "ls", "--all", "--refresh", "--json")
	if code != 0 {
		t.Fatalf("ls --all --refresh --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "ls.schema.json", out)

	// 16. down --json (daemon running)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "down", "--json")
	if code != 0 {
		t.Fatalf("down --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "down.schema.json", out)

	// 17. db reset --json (after stopping services so Windows releases SQLite handles cleanly)
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "db", "reset", "--json")
	if code != 0 {
		t.Fatalf("db reset --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "db-reset.schema.json", out)

	// 18. clean --json
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "clean", "--json")
	if code != 0 {
		t.Fatalf("clean --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "clean.schema.json", out)

	// Intent: the clean --merged ask - its report has its own documented shape.
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "clean", "--merged", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("clean --merged --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "clean.schema.json", out)

	// 19. hook variants: post-checkout skipped (flag=0), session-start, post-checkout (flag=1), worktree-remove
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hook", "post-checkout", "aaa", "bbb", "0", "--json")
	if code != 0 {
		t.Fatalf("hook post-checkout flag=0 failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hook.schema.json", out)

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hook", "session-start", "--json")
	if code != 0 {
		t.Fatalf("hook session-start failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hook.schema.json", out)

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hook", "post-checkout", "aaa", "bbb", "1", "--json")
	if code != 0 {
		t.Fatalf("hook post-checkout flag=1 failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hook.schema.json", out)

	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hook", "worktree-remove", "--json")
	if code != 0 {
		t.Fatalf("hook worktree-remove failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "hook.schema.json", out)

	// 20. wt rm --json
	for _, br := range []string{"feat/no-hydrate", "feat/hydrated", "feat/with-up"} {
		code, out, errOut = runCLI(t, bin, repoDir, homeDir, "wt", "rm", br, "--force", "--json")
		if code != 0 {
			t.Fatalf("wt rm %s --json failed: %s / %s", br, out, errOut)
		}
		validateAgainstSchema(t, schemas, seen, "wt-rm.schema.json", out)
	}

	// 21. gc --deps --json (after cleaning main repo too so pool can be evicted)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "clean", "--json")
	if code != 0 {
		t.Fatalf("main clean --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "clean.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "gc", "--deps", "--json")
	if code != 0 {
		t.Fatalf("gc --deps --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "gc.schema.json", out)

	// Run a second gc --deps --json when nothing remains to cover removed: null
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "gc", "--deps", "--json")
	if code != 0 {
		t.Fatalf("second gc --deps --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "gc.schema.json", out)

	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "gc", "--db", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("gc --db --dry-run --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "gc.schema.json", out)

	// 22. error envelope WITH details (service readiness failure -> SERVICE_NOT_READY)
	badRepo := t.TempDir()
	runGitClean(t, badRepo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(badRepo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "badsvc"

[proxy]
port = %d

[services.broken]
cmd = "node -e \"console.error('fatal boot'); process.exit(2)\""
ready = "http://127.0.0.1:${PORT}/health"
`, proxyPort))
	runGitClean(t, badRepo, "add", "arboveil.toml")
	runGitClean(t, badRepo, "commit", "-m", "bad service")

	code, out, _ = runCLI(t, bin, badRepo, homeDir, "up", "--timeout", "2", "--json")
	if code == 0 {
		t.Fatalf("expected failing service up to return non-zero")
	}
	validateAgainstSchema(t, schemas, seen, "error.schema.json", out)
	var errWithDetails struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(out), &errWithDetails); err != nil || len(errWithDetails.Details) == 0 {
		t.Fatalf("expected error envelope with non-empty details, got: %s", out)
	}

	// 23. daemon stop --json (while running)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "daemon", "stop", "--json")
	if code != 0 {
		t.Fatalf("daemon stop (running) failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "daemon-stop.schema.json", out)

	// The bundled skill lifecycle shares one output contract outside Git.
	for _, op := range []string{"install", "status", "update", "uninstall"} {
		code, out, stderr := runCLI(t, bin, t.TempDir(), homeDir, "skill", op, "--global", "--user-home", homeDir, "--json")
		if code != 0 {
			t.Fatalf("skill %s: %s / %s", op, out, stderr)
		}
		validateAgainstSchema(t, schemas, seen, "skill.schema.json", out)
	}

	// The guide upgrade retains the lifecycle schema across both shipped versions.
	for _, version := range []string{"1", "2"} {
		old, err := os.ReadFile(filepath.Join("..", "onboarding", "testdata", "skill_v"+version+".md"))
		old = []byte(strings.ReplaceAll(string(old), "\r\n", "\n"))
		if err != nil {
			t.Fatal(err)
		}
		oldHome := t.TempDir()
		oldPath := filepath.Join(oldHome, ".agents", "skills", "arboveil", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(oldPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oldPath, old, 0600); err != nil {
			t.Fatal(err)
		}
		for _, op := range []string{"status", "update"} {
			code, out, stderr := runCLI(t, bin, t.TempDir(), homeDir, "skill", op, "--global", "--targets", "codex", "--user-home", oldHome, "--json")
			if code != 0 {
				t.Fatalf("old skill %s: %s / %s", op, out, stderr)
			}
			validateAgainstSchema(t, schemas, seen, "skill.schema.json", out)
			want := `"version":"` + version + `"`
			if op == "update" {
				want = `"bundled_version":"3"`
			}
			if !strings.Contains(strings.ReplaceAll(out, " ", ""), want) {
				t.Fatalf("skill %s lacks %s: %s", op, want, out)
			}
		}
	}

	// bypass lifecycle (on / bypassed up / status / off)
	for _, args := range [][]string{
		{"bypass", "on", "--project", "--reason", "schema check", "--json"},
		{"bypass", "status", "--json"},
	} {
		code, out, stderr := runCLI(t, bin, repoDir, homeDir, args...)
		if code != 0 {
			t.Fatalf("%v: %s / %s", args, out, stderr)
		}
		validateAgainstSchema(t, schemas, seen, "bypass.schema.json", out)
	}
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "up", "--json")
	if code != 0 {
		t.Fatalf("bypassed up --json failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "up.schema.json", out)
	code, out, errOut = runCLI(t, bin, repoDir, homeDir, "bypass", "off", "--project", "--json")
	if code != 0 {
		t.Fatalf("bypass off failed: %s / %s", out, errOut)
	}
	validateAgainstSchema(t, schemas, seen, "bypass.schema.json", out)

	for _, name := range expectedSchemaFiles {
		if !seen[name] {
			t.Fatalf("schema %q was never validated against real CLI output", name)
		}
	}
}
