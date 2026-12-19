package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/health"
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

// Intent: ARBO-42 Part 1 item 1 - ARBOVEIL_DISABLE=1 and local gitignored bypass on/off/status.
func TestBypassAndKillSwitch(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, ".gitignore"), ".arboveil/\n")
	runGitClean(t, repoDir, "add", ".gitignore")
	runGitClean(t, repoDir, "commit", "-m", "init")

	// Kill switch via ARBOVEIL_DISABLE=1 exits 0 with bypassed JSON.
	code, out, errOut := runCLIWithInput(t, bin, repoDir, homeDir, "", []string{"ARBOVEIL_DISABLE=1"}, "status", "--json")
	if code != 0 {
		t.Fatalf("expected ARBOVEIL_DISABLE=1 status exit 0, got %d (%s / %s)", code, out, errOut)
	}
	var envResp map[string]any
	if err := json.Unmarshal([]byte(out), &envResp); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out)
	}
	if envResp["ok"] != true || envResp["bypassed"] != true || envResp["mode"] != "harness_default" {
		t.Fatalf("unexpected kill switch output: %s", out)
	}

	// Project bypass on/status/off keeps git working tree clean.
	code, out, errOut = runCLIWithInput(t, bin, repoDir, homeDir, "", nil, "bypass", "on", "--project", "--reason", "git upgrade", "--json")
	if code != 0 {
		t.Fatalf("bypass on failed: %d (%s / %s)", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".arboveil", "bypass.json")); err != nil {
		t.Fatalf("expected .arboveil/bypass.json to exist: %v", err)
	}
	if statusOut := runGitOut(t, repoDir, "status", "--porcelain"); strings.TrimSpace(statusOut) != "" {
		t.Fatalf("bypass on dirtied tracked files: %s", statusOut)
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

// Intent: ARBO-42 Part 1 items 2-3 - fail-open hook runner, HOOK_PAYLOAD_DRIFT, harness-native JSON, --strict opt-out.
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

	// Non-native --json with --strict returns exit 1 (never exit 2) and HOOK_PAYLOAD_DRIFT.
	code, out, errOut := runCLIWithInput(t, bin, repoDir, homeDir, `{"CWD":"`+filepath.ToSlash(repoDir)+`"}`, nil, "hook", "session-start", "--strict", "--json")
	if code != 1 {
		t.Fatalf("expected --strict exit 1 on drifted casing, got %d (out=%q err=%q)", code, out, errOut)
	}
	if !strings.Contains(out, "HOOK_PAYLOAD_DRIFT") {
		t.Fatalf("expected HOOK_PAYLOAD_DRIFT in strict JSON output, got %q", out)
	}
}

// Intent: Captain selection breaker_mode=auto-breaker - trip on 1 drift or 2 runtime failures, reset on version change, doctor pass, or bypass off.
func TestAutoBreakerLifecycle(t *testing.T) {
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	masker := redact.NewMasker()

	// Safety-guard errors (fallback_safe: false) MUST NEVER trip the breaker.
	st := health.RecordFailure(homeDir, repoDir, "claude", "LIVE_KEY_BLOCKED", "secret sk_live_1234567890abcdef", "0.1.0", "git version 2.54.0", masker)
	if st.Open {
		t.Fatalf("LIVE_KEY_BLOCKED must never open the circuit breaker")
	}
	open, _, _ := health.CheckBreaker(homeDir, repoDir, "claude", "0.1.0", "git version 2.54.0")
	if open {
		t.Fatalf("expected breaker closed after safety guard error")
	}

	// 1st runtime error should not trip yet; 2nd consecutive opens it.
	health.RecordFailure(homeDir, repoDir, "codex", "HOOK_TIMEOUT", "timeout 1", "0.1.0", "git version 2.54.0", masker)
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "codex", "0.1.0", "git version 2.54.0"); open {
		t.Fatalf("expected breaker closed after 1 timeout failure")
	}
	health.RecordFailure(homeDir, repoDir, "codex", "HOOK_TIMEOUT", "timeout 2", "0.1.0", "git version 2.54.0", masker)
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "codex", "0.1.0", "git version 2.54.0"); !open {
		t.Fatalf("expected breaker open after 2 consecutive timeout failures")
	}

	// Scoped to repo/harness: another harness stays closed.
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "gemini", "0.1.0", "git version 2.54.0"); open {
		t.Fatalf("expected breaker for gemini to remain closed")
	}

	// Version change auto-resets breaker.
	open, _, autoReset := health.CheckBreaker(homeDir, repoDir, "codex", "0.2.0", "git version 2.54.0")
	if open || !autoReset {
		t.Fatalf("expected version change to auto-reset breaker, got open=%t autoReset=%t", open, autoReset)
	}

	// Confirmed HOOK_PAYLOAD_DRIFT trips immediately on 1 failure.
	health.RecordFailure(homeDir, repoDir, "gemini", "HOOK_PAYLOAD_DRIFT", "missing cwd", "0.1.0", "git version 2.54.0", masker)
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "gemini", "0.1.0", "git version 2.54.0"); !open {
		t.Fatalf("expected HOOK_PAYLOAD_DRIFT to open breaker on 1st failure")
	}

	// ResetRepoBreakers clears it cleanly.
	if n := health.ResetRepoBreakers(homeDir, repoDir, "test reset"); n != 1 {
		t.Fatalf("expected 1 breaker cleared, got %d", n)
	}
	if open, _, _ := health.CheckBreaker(homeDir, repoDir, "gemini", "0.1.0", "git version 2.54.0"); open {
		t.Fatalf("expected breaker closed after ResetRepoBreakers")
	}
}

// Intent: ARBO-42 Part 1 item 7 - fallback classification keeps safety guards strictly fallback_safe=false.
func TestFallbackClassification(t *testing.T) {
	mustStop := []string{
		"LIVE_KEY_BLOCKED",
		"LEASE_CHANGED",
		"LEASE_REPLACE_FAILED",
		"STALE_LEASE",
		"WORKTREE_DIRTY",
		"WORKTREE_REMOVE_FAILED",
		"DEP_UNLINK_FAILED",
		"DEP_UNSAFE_TARGET",
		"UNVERIFIED_CLEANUP",
	}
	for _, code := range mustStop {
		cls := aperr.Classify(code)
		if cls.FallbackSafe {
			t.Errorf("%s must be fallback_safe=false, got true", code)
		}
		if cls.RecommendedMode != "stop" {
			t.Errorf("%s must recommend stop, got %q", code, cls.RecommendedMode)
		}
	}

	mustFailOpen := []string{
		"HOOK_PAYLOAD_DRIFT",
		"HOOK_TIMEOUT",
		"GIT_CONTRACT_DRIFT",
		"DEP_TIER1_DRIFT",
		"STARTUP_FAILED",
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
