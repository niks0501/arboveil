package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
	"github.com/niks0501/arboveil/internal/onboarding"
	"github.com/niks0501/arboveil/internal/redact"
)

func runCLIWithInput(t *testing.T, bin, cwd, home, stdin string, extraEnv []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "ARBOVEIL_HOME="+home, "CI=1")
	cmd.Env = append(cmd.Env, extraEnv...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("exec failed: %v", err)
		}
	}
	return code, stdout.String(), stderr.String()
}

// Intent: ARBO-42 Part 1 item 1 - ARBOVEIL_DISABLE=1 and local gitignored bypass on/off/status
// even when the repository has no .gitignore entry for .arboveil/.
func TestBypassAndKillSwitch(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, repoDir, homeDir, "daemon", "stop") }()
	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, "README.md"), "hello\n")
	runGitClean(t, repoDir, "add", "README.md")
	runGitClean(t, repoDir, "commit", "-m", "init")

	// Kill switch via ARBOVEIL_DISABLE=1 skips setup commands (up) with exit 0 and bypassed JSON.
	code, out, errOut := runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_DISABLE=1"}, "up", "--json")
	if code != 0 {
		t.Fatalf("expected ARBOVEIL_DISABLE=1 up exit 0, got %d (%s / %s)", code, out, errOut)
	}
	var envResp map[string]any
	if err := json.Unmarshal([]byte(out), &envResp); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out)
	}
	if envResp["ok"] != true || envResp["bypassed"] != true || envResp["mode"] != "harness_default" {
		t.Fatalf("unexpected kill switch output: %s", out)
	}

	// Under ARBOVEIL_DISABLE=1, exec, wt new, and wt add must fail loudly (exit 1, code BYPASSED).
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_DISABLE=1"}, "exec", "--json", "--", "echo", "should-not-run")
	if code != 1 || !strings.Contains(out, `"code": "BYPASSED"`) {
		t.Fatalf("expected exec under ARBOVEIL_DISABLE=1 to fail with BYPASSED, got %d out=%q err=%q", code, out, errOut)
	}
	for _, wtSub := range []string{"new", "add"} {
		code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_DISABLE=1"}, "wt", wtSub, "feat/blocked", "--json")
		if code != 1 || !strings.Contains(out, `"code": "BYPASSED"`) {
			t.Fatalf("expected wt %s under ARBOVEIL_DISABLE=1 to fail with BYPASSED, got %d out=%q err=%q", wtSub, code, out, errOut)
		}
	}
	// Read-only commands like ls still run normally under ARBOVEIL_DISABLE=1.
	lsPort := itoa(pickFreePort(t))
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_DISABLE=1", "ARBOVEIL_PROXY_PORT=" + lsPort}, "ls", "--json")
	if code != 0 || strings.Contains(out, `"bypassed": true`) {
		t.Fatalf("expected ls under ARBOVEIL_DISABLE=1 to run normally, got %d out=%q err=%q", code, out, errOut)
	}

	// Project bypass on without a .gitignore must add .arboveil/ to .git/info/exclude so status stays clean.
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "on", "--project", "--reason", "git upgrade", "--json")
	if code != 0 {
		t.Fatalf("bypass on failed: %d (%s / %s)", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".arboveil", "bypass.json")); err != nil {
		t.Fatalf("expected .arboveil/bypass.json to exist: %v", err)
	}
	if statusOut := runGitOut(t, repoDir, "status", "--porcelain"); strings.TrimSpace(statusOut) != "" {
		t.Fatalf("bypass on dirtied tracked/untracked files without .gitignore: %s", statusOut)
	}

	// Bypassed runtime command exits 0 with harness_default.
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "up", "--json")
	if code != 0 || !strings.Contains(out, `"bypassed": true`) || !strings.Contains(out, `"harness_default"`) {
		t.Fatalf("expected bypassed up exit 0, got %d (%s / %s)", code, out, errOut)
	}

	// Global bypass on/status/off works independently of project bypass.
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "on", "--global", "--reason", "global pause", "--json")
	if code != 0 {
		t.Fatalf("global bypass on failed: %d (%s / %s)", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(homeDir, "bypass.json")); err != nil {
		t.Fatalf("expected global bypass.json to exist: %v", err)
	}

	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "status", "--json")
	if code != 0 {
		t.Fatalf("bypass status failed: %d (%s / %s)", code, out, errOut)
	}
	var stResp map[string]any
	if err := json.Unmarshal([]byte(out), &stResp); err != nil {
		t.Fatalf("invalid status json: %v (%s)", err, out)
	}
	if stResp["global"] != true || stResp["project"] != true || stResp["bypassed"] != true {
		t.Fatalf("expected both global and project bypass active, got: %s", out)
	}

	// Clear both.
	code, _, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "off", "--project", "--json")
	if code != 0 {
		t.Fatalf("project bypass off failed: %d (%s)", code, errOut)
	}
	code, _, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "off", "--global", "--json")
	if code != 0 {
		t.Fatalf("global bypass off failed: %d (%s)", code, errOut)
	}
}

func runGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
	}
	return string(out)
}

// Intent: ARBO-42 Part 1 items 2-3 - fail-open hook runner, HOOK_PAYLOAD_DRIFT vs HOOK_PAYLOAD_INVALID,
// harness-native JSON, broken-config fallback, ARBOVEIL_HOOK_TIMEOUT, and --strict opt-out.
func TestFailOpenHooksAndDrift(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, ".gitignore"), ".arboveil/\n")
	runGitClean(t, repoDir, "add", ".gitignore")
	runGitClean(t, repoDir, "commit", "-m", "init")

	// Drifted stdin payload (missing expected path key) in default fail-open mode -> exit 0, HOOK_PAYLOAD_DRIFT recorded.
	drifted := `{"unexpected_key": true}`
	for _, host := range []string{"claude", "codex", "gemini", "antigravity"} {
		hHome := t.TempDir()
		code, out, errOut := runCLIWithInput(t, bin, repoDir, hHome, drifted, nil, "hook", "session-start", host)
		if code != 0 {
			t.Fatalf("host %s: expected exit 0 on drifted payload, got %d (out=%q err=%q)", host, code, out, errOut)
		}
		if !strings.Contains(errOut, "HOOK_PAYLOAD_DRIFT") {
			t.Fatalf("host %s: expected HOOK_PAYLOAD_DRIFT on stderr, got %q", host, errOut)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
			t.Fatalf("host %s: expected valid JSON on stdout, got %q (%v)", host, out, err)
		}
		switch host {
		case "claude", "codex":
			if _, ok := obj["hookSpecificOutput"]; !ok {
				t.Fatalf("host %s: expected hookSpecificOutput fallback JSON, got %q", host, out)
			}
		case "gemini":
			if _, ok := obj["systemMessage"]; !ok {
				t.Fatalf("host %s: expected systemMessage fallback JSON, got %q", host, out)
			}
		case "antigravity":
			if len(obj) != 0 {
				t.Fatalf("host %s: expected quiet {} fallback JSON, got %q", host, out)
			}
		}
		hf := health.LoadHealth(hHome)
		if len(hf.Failures) != 1 || hf.Failures[0].Code != "HOOK_PAYLOAD_DRIFT" {
			t.Fatalf("host %s: expected HOOK_PAYLOAD_DRIFT recorded in health.json, got %+v", host, hf.Failures)
		}
	}

	// Malformed JSON is classified as HOOK_PAYLOAD_INVALID (not 1-strike HOOK_PAYLOAD_DRIFT).
	invHome := t.TempDir()
	code, _, errOut := runCLIWithInput(t, bin, repoDir, invHome, `{not-json`, nil, "hook", "session-start", "codex")
	if code != 0 || !strings.Contains(errOut, "HOOK_PAYLOAD_INVALID") {
		t.Fatalf("expected exit 0 HOOK_PAYLOAD_INVALID on malformed JSON, got %d err=%q", code, errOut)
	}
	if open, _, _ := health.CheckBreaker(invHome, repoDir, "codex", "dev", gitwt.GitVersion()); open {
		t.Fatalf("expected malformed JSON not to trip 1-strike drift breaker")
	}

	// Non-native --json with --strict returns exit 1 (never exit 2) and HOOK_PAYLOAD_DRIFT.
	code, out, errOut := runCLIWithInput(t, bin, repoDir, homeDir, `{"CWD":"`+filepath.ToSlash(repoDir)+`"}`, nil, "hook", "session-start", "--strict", "--json")
	if code != 1 {
		t.Fatalf("expected --strict exit 1 on drifted casing, got %d (out=%q err=%q)", code, out, errOut)
	}
	if !strings.Contains(out, "HOOK_PAYLOAD_DRIFT") {
		t.Fatalf("expected HOOK_PAYLOAD_DRIFT in strict JSON output, got %q", out)
	}

	// Broken arboveil.toml fails open (exit 0) in default mode and exits 1 in --strict mode.
	badRepo := t.TempDir()
	runGitClean(t, badRepo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(badRepo, "arboveil.toml"), "version = [broken toml\n")
	runGitClean(t, badRepo, "add", "arboveil.toml")
	runGitClean(t, badRepo, "commit", "-m", "broken config")

	badHome := t.TempDir()
	code, out, errOut = runCLIWithInput(t, bin, badRepo, badHome, "", nil, "hook", "session-start", "--json")
	if code != 0 || !strings.Contains(out, `"bypassed": true`) || !strings.Contains(errOut, "CONFIG_PARSE_ERROR") {
		t.Fatalf("expected broken config hook to fail open, got %d out=%q err=%q", code, out, errOut)
	}
	code, out, _ = runCLIWithInput(t, bin, badRepo, badHome, "", nil, "hook", "session-start", "--strict", "--json")
	if code != 1 || !strings.Contains(out, "CONFIG_PARSE_ERROR") {
		t.Fatalf("expected broken config --strict hook exit 1, got %d out=%q", code, out)
	}

	// ARBOVEIL_HOOK_TIMEOUT cuts off a slow stdin read, emits HOOK_STDIN_TIMEOUT, and counts toward the breaker.
	var toutOut, toutErr bytes.Buffer
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	defer pr.Close()
	t.Setenv("ARBOVEIL_HOOK_TIMEOUT", "100ms")
	toutHome := t.TempDir()
	runner := &cli.Runner{
		Stdin:   pr,
		Stdout:  &toutOut,
		Stderr:  &toutErr,
		Masker:  redact.NewMasker(),
		JSONOut: true,
		Cwd:     repoDir,
		HomeDir: toutHome,
	}
	if code := runner.Run([]string{"hook", "session-start", "--json"}); code != 0 {
		t.Fatalf("expected timed-out hook exit 0 fail-open, got %d (out=%s err=%s)", code, toutOut.String(), toutErr.String())
	}
	if !strings.Contains(toutErr.String(), "HOOK_STDIN_TIMEOUT") || !strings.Contains(toutOut.String(), `"code": "HOOK_STDIN_TIMEOUT"`) {
		t.Fatalf("expected HOOK_STDIN_TIMEOUT fallback output, got out=%q err=%q", toutOut.String(), toutErr.String())
	}
	if hf := health.LoadHealth(toutHome); len(hf.Failures) != 1 || hf.Failures[0].Code != "HOOK_STDIN_TIMEOUT" {
		t.Fatalf("expected HOOK_STDIN_TIMEOUT recorded in health.json, got %+v", hf.Failures)
	}
	// Second consecutive stdin timeout opens the breaker.
	toutOut.Reset()
	toutErr.Reset()
	runner2 := &cli.Runner{
		Stdin:   pr,
		Stdout:  &toutOut,
		Stderr:  &toutErr,
		Masker:  redact.NewMasker(),
		JSONOut: true,
		Cwd:     repoDir,
		HomeDir: toutHome,
	}
	if code := runner2.Run([]string{"hook", "session-start", "--json"}); code != 0 {
		t.Fatalf("expected second stdin timeout exit 0, got %d", code)
	}
	if open, _, _ := health.CheckBreaker(toutHome, repoDir, "session-start", "dev", gitwt.GitVersion()); !open {
		t.Fatalf("expected 2 consecutive HOOK_STDIN_TIMEOUT failures to open breaker")
	}
}

// Intent: auto-breaker trips on 1 drift or 2 consecutive eligible runtime failures, short-circuits hooks,
// never suppresses worktree-remove or safety guards, scrubs secrets, and resets on version change, valid
// payload after drift, passing doctor, or bypass off.
func TestAutoBreakerLifecycle(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"), "version = 2\nproject = \"brktest\"\n[proxy]\nport = "+itoa(pickFreePort(t))+"\n[deps]\nstrategy = \"none\"\n[database]\nmode = \"none\"\n")
	runGitClean(t, repoDir, "add", "arboveil.toml")
	runGitClean(t, repoDir, "commit", "-m", "init")

	masker := redact.NewMasker()
	secret := "sk_live_test_secret_9876543210"

	// Safety-guard errors (fallback_safe: false) MUST NEVER trip the breaker and secrets MUST be scrubbed in health.json.
	st := health.RecordFailure(homeDir, repoDir, "claude", "LIVE_KEY_BLOCKED", "secret "+secret, "0.1.0", "git version 2.54.0", masker)
	if st.Open {
		t.Fatalf("LIVE_KEY_BLOCKED must never open the circuit breaker")
	}
	rawHealth, err := os.ReadFile(health.HealthPath(homeDir))
	if err != nil {
		t.Fatalf("expected health.json written: %v", err)
	}
	if strings.Contains(string(rawHealth), secret) {
		t.Fatalf("secret leaked into health.json: %s", string(rawHealth))
	}

	// Non-consecutive runtime failures must NOT trip the breaker (RecordSuccess resets the count).
	health.RecordFailure(homeDir, repoDir, "codex", "DAEMON_START_TIMEOUT", "timeout 1", "0.1.0", "git version 2.54.0", masker)
	health.RecordSuccess(homeDir, repoDir, "codex")
	health.RecordFailure(homeDir, repoDir, "codex", "DAEMON_START_TIMEOUT", "timeout 2", "0.1.0", "git version 2.54.0", masker)
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "codex", "0.1.0", "git version 2.54.0"); open {
		t.Fatalf("expected non-consecutive timeout failures not to open breaker")
	}
	// 2nd consecutive timeout DOES open it.
	health.RecordFailure(homeDir, repoDir, "codex", "DAEMON_START_TIMEOUT", "timeout 3", "0.1.0", "git version 2.54.0", masker)
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "codex", "0.1.0", "git version 2.54.0"); !open {
		t.Fatalf("expected breaker open after 2 consecutive DAEMON_START_TIMEOUT failures")
	}

	// Version change auto-resets breaker.
	open, _, autoReset := health.CheckBreaker(homeDir, repoDir, "codex", "0.2.0", "git version 2.54.0")
	if open || !autoReset {
		t.Fatalf("expected version change to auto-reset breaker, got open=%t autoReset=%t", open, autoReset)
	}

	// Through built CLI: 1 HOOK_PAYLOAD_DRIFT trips claude breaker; next drifted call short-circuits with BREAKER_OPEN;
	// a valid payload closes the drift-tripped breaker (harness update).
	cliHome := t.TempDir()
	code, out, errOut := runCLIWithInput(t, bin, repoDir, cliHome, `{"bad_key":1}`, nil, "hook", "session-start", "claude")
	if code != 0 || !strings.Contains(errOut, "HOOK_PAYLOAD_DRIFT") {
		t.Fatalf("expected initial drift fail-open, got %d out=%q err=%q", code, out, errOut)
	}
	code, out, errOut = runCLIWithInput(t, bin, repoDir, cliHome, `{"bad_key":1}`, nil, "hook", "session-start", "claude")
	if code != 0 || !strings.Contains(out, "BREAKER_OPEN") {
		t.Fatalf("expected second call short-circuited by BREAKER_OPEN, got %d out=%q err=%q", code, out, errOut)
	}
	validPayload, _ := json.Marshal(map[string]any{"cwd": repoDir, "hook_event_name": "SessionStart", "source": "startup", "session_id": "s1"})
	code, out, errOut = runCLIWithInput(t, bin, repoDir, cliHome, string(validPayload), nil, "hook", "session-start", "claude")
	if code != 0 || strings.Contains(out, "BREAKER_OPEN") {
		t.Fatalf("expected valid payload to reset drift breaker, got %d out=%q err=%q", code, out, errOut)
	}

	// Doctor pass resets an open breaker via CLI.
	code, _, _ = runCLIWithInput(t, bin, repoDir, cliHome, `{"bad_key":1}`, nil, "hook", "session-start", "gemini")
	if code != 0 {
		t.Fatalf("expected gemini drift fail-open")
	}
	if open, _, _ := health.CheckBreaker(cliHome, repoDir, "gemini", "dev", gitwt.GitVersion()); !open {
		t.Fatalf("expected gemini breaker to be open before doctor reset")
	}
	code, out, errOut = runCLIWithInput(t, bin, repoDir, cliHome, "", nil, "doctor", "--json")
	if code != 0 {
		t.Fatalf("expected doctor pass to reset breaker, got %d (%s / %s)", code, out, errOut)
	}
	if open, _, _ := health.CheckBreaker(cliHome, repoDir, "gemini", "dev", gitwt.GitVersion()); open {
		t.Fatalf("expected doctor pass to close gemini breaker")
	}

	// bypass off resets an open breaker via CLI.
	code, _, _ = runCLIWithInput(t, bin, repoDir, cliHome, `{"bad_key":1}`, nil, "hook", "session-start", "codex")
	if code != 0 {
		t.Fatalf("expected codex drift fail-open")
	}
	if open, _, _ := health.CheckBreaker(cliHome, repoDir, "codex", "dev", gitwt.GitVersion()); !open {
		t.Fatalf("expected codex breaker to be open before bypass off reset")
	}
	code, out, errOut = runCLIWithInput(t, bin, repoDir, cliHome, "", nil, "bypass", "off", "--project", "--json")
	if code != 0 {
		t.Fatalf("expected bypass off to succeed, got %d (%s / %s)", code, out, errOut)
	}
	if open, _, _ := health.CheckBreaker(cliHome, repoDir, "codex", "dev", gitwt.GitVersion()); open {
		t.Fatalf("expected bypass off to close codex breaker")
	}
}

// Intent: ARBO-42 Part 1 item 7 - fallback classification keeps real safety-guard codes strictly fallback_safe=false
// and real daemon/integration drift codes fallback_safe=true and breaker-eligible.
func TestFallbackClassification(t *testing.T) {
	mustStop := []string{
		"LIVE_KEY_BLOCKED",
		"LEASE_CHANGED",
		"LEASE_REPLACE_FAILED",
		"WORKTREE_DIRTY",
		"WORKTREE_UNPUSHED_COMMITS",
		"WORKTREE_REMOVE_FAILED",
		"WORKTREE_GIT_CHECK_FAILED",
		"DEP_UNLINK_FAILED",
		"DEP_UNSAFE_TARGET",
		"MIGRATION_STILL_RUNNING",
		"SERVICE_STOP_FAILED",
		"DB_NOT_OWNED",
		"SHADOW_DB_NOT_OWNED",
		"SHADOW_DB_UNVERIFIED",
		"DB_RESET_NEEDS_HYDRATE",
		"SQLITE_PATH_REDIRECTED",
	}
	for _, code := range mustStop {
		cls := aperr.Classify(code)
		if cls.FallbackSafe {
			t.Errorf("%s must be fallback_safe=false, got true", code)
		}
		if cls.RecommendedMode != "stop" {
			t.Errorf("%s must recommend stop, got %q", code, cls.RecommendedMode)
		}
		if cli.HookShouldFailOpen(code, true) || cli.HookShouldFailOpen(code, false) {
			t.Errorf("HookShouldFailOpen(%q, true/false) must be false for safety guards", code)
		}
	}

	mustFailOpen := []string{
		"HOOK_PAYLOAD_DRIFT",
		"HOOK_PAYLOAD_INVALID",
		"HOOK_PANIC",
		"HOOK_TIMEOUT",
		"GIT_CONTRACT_DRIFT",
		"DEP_TIER1_DRIFT",
		"STARTUP_FAILED",
		"DAEMON_START_TIMEOUT",
		"DAEMON_LOCK_TIMEOUT",
		"DAEMON_SPAWN_FAILED",
		"DAEMON_RPC_FAILED",
		"DAEMON_ERROR",
		"PROXY_BIND_FAILED",
		"BYPASSED",
		"BREAKER_OPEN",
	}
	for _, code := range mustFailOpen {
		cls := aperr.Classify(code)
		if !cls.FallbackSafe {
			t.Errorf("%s must be fallback_safe=true, got false", code)
		}
		if cls.RecommendedMode != "harness_default" {
			t.Errorf("%s must recommend harness_default, got %q", code, cls.RecommendedMode)
		}
		if !cli.HookShouldFailOpen(code, true) {
			t.Errorf("HookShouldFailOpen(%q, true) = false, want true", code)
		}
		if cli.HookShouldFailOpen(code, false) {
			t.Errorf("HookShouldFailOpen(%q, false) = true, want false when failOpen=false", code)
		}
	}

	// Ensure CLI emits classification in error JSON envelope.
	var stdout, stderr bytes.Buffer
	r := &cli.Runner{
		Stdout:  &stdout,
		Stderr:  &stderr,
		Masker:  redact.NewMasker(),
		JSONOut: true,
		Cwd:     t.TempDir(),
		HomeDir: t.TempDir(),
	}
	if code := r.Run([]string{"unknown-subcmd", "--json"}); code != 1 {
		t.Fatalf("expected exit 1, got %d", code)
	}
	var env struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("invalid error JSON: %v (%s)", err, stdout.String())
	}
	for _, k := range []string{"category", "fallback_safe", "recommended_mode", "fallback_hint"} {
		if _, ok := env.Details[k]; !ok {
			t.Fatalf("expected details.%s in error JSON, got %v", k, env.Details)
		}
	}
}

// Intent: ARBO-42 Part 1 item 4 - upgrading the previous managed post-checkout hook succeeds cleanly
// without INTEGRATION_CONFLICT, does not exit early, and preserves user lines after the managed block.
func TestGitPostCheckoutUpgradeAndFallthrough(t *testing.T) {
	repo := t.TempDir()
	runGitClean(t, repo, "init", "-b", "main")
	hooksDir := filepath.Join(repo, ".git", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldHook := "#!/bin/sh\n# arboveil:start\nif command -v arboveil >/dev/null 2>&1; then\n  arboveil hook post-checkout \"$@\"\nfi\n# arboveil:end\necho after-block\n"
	hookPath := filepath.Join(hooksDir, "post-checkout")
	mustWriteFile(t, hookPath, oldHook)

	if _, err := onboarding.Integrate(repo, []string{"git"}); err != nil {
		t.Fatalf("expected old managed post-checkout block to upgrade cleanly, got: %v", err)
	}
	b, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "ARBOVEIL_DISABLE") {
		t.Fatalf("expected upgraded hook to check ARBOVEIL_DISABLE, got:\n%s", text)
	}
	if strings.Contains(text, "exit 0") {
		t.Fatalf("upgraded hook must not exit 0 and skip user lines after the block:\n%s", text)
	}
	if !strings.Contains(text, "echo after-block") {
		t.Fatalf("expected user line after block to be preserved:\n%s", text)
	}
}

// Intent: f-hook-timeout-detach - short ARBOVEIL_HOOK_TIMEOUT returns exit 0 immediately with
// "setup continues in the background", does not open the breaker, and detached daemon provisioning still completes.
func TestHookTimeoutDetachesSetup(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, repoDir, homeDir, "daemon", "stop") }()

	runGitClean(t, repoDir, "init", "-b", "main")
	marker := filepath.Join(t.TempDir(), "done.txt")
	port := pickFreePort(t)
	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"),
		"version = 2\nproject = \"detach\"\n[proxy]\nport = "+itoa(port)+"\n[deps]\nstrategy = \"none\"\n[database]\nmode = \"none\"\n[hooks]\npost_hydrate = [\"node -e \\\"setTimeout(()=>require('fs').writeFileSync('"+filepath.ToSlash(marker)+"','ok'), 1200)\\\"\"]\n")
	runGitClean(t, repoDir, "add", "arboveil.toml")
	runGitClean(t, repoDir, "commit", "-m", "init")

	// Start daemon ahead of time so the hook hits the slow hydrate step rather than daemon startup.
	if code, out, errOut := runCLI(t, bin, repoDir, homeDir, "daemon", "start", "--proxy-port", itoa(port), "--json"); code != 0 {
		t.Fatalf("daemon start failed: %d out=%s err=%s", code, out, errOut)
	}

	code, out, errOut := runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_HOOK_TIMEOUT=400ms"}, "hook", "session-start", "--json")
	if code != 0 {
		t.Fatalf("expected timed-out hook exit 0, got %d out=%q err=%q", code, out, errOut)
	}
	if !strings.Contains(out, `"code": "HOOK_TIMEOUT"`) || !strings.Contains(errOut, "setup continues in the background") {
		t.Fatalf("expected HOOK_TIMEOUT with background message, got out=%q err=%q", out, errOut)
	}
	// Must not record a failure or open the breaker on detached setup client timeout.
	hf := health.LoadHealth(homeDir)
	for _, f := range hf.Failures {
		if f.Harness == "session-start" {
			t.Fatalf("expected no session-start failure recorded on detached setup timeout, got %+v", f)
		}
	}
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "session-start", "dev", gitwt.GitVersion()); open {
		t.Fatalf("expected detached setup HOOK_TIMEOUT not to open circuit breaker")
	}

	// Wait for the daemon-side lease to appear via `arboveil status --json` after the hook returned.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		stCode, stOut, _ := runCLI(t, bin, repoDir, homeDir, "status", "--json")
		if stCode == 0 && strings.Contains(stOut, `"ok": true`) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("detached setup did not record worktree lease after hook returned")
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
