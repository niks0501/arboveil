package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Project startup must use native payloads and never prepare a sibling or repeat project commands.
func TestProjectStartup(t *testing.T) {
	bin, repo, home := buildTestBinary(t), t.TempDir(), t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, repo, home, "daemon", "stop") }()
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "startup"
[proxy]
port = %d
[hooks]
post_hydrate = ["echo prepared >> runs.log"]
`, pickFreePort(t)))
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "initial")
	wt := filepath.Join(t.TempDir(), "feature branch")
	runGitClean(t, repo, "worktree", "add", "-b", "feature", wt)
	schemas := loadAllSchemas(t)
	for range 2 {
		code, out, stderr := runCLI(t, bin, wt, home, "integrate", "--startup", "claude,codex,gemini,antigravity", "--json")
		if code != 0 {
			t.Fatal(out, stderr)
		}
		validateAgainstSchema(t, schemas, map[string]bool{}, "integrate.schema.json", out)
	}
	call := func(event, host string, input []byte) {
		t.Helper()
		args := []string{"--home", home, "hook", event}
		if host != "" {
			args = append(args, host)
		}
		cmd := exec.Command(bin, args...)
		cmd.Dir = wt
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		want := ""
		if host == "antigravity" || host == "gemini" {
			want = "{}"
		}
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("%s: %v %s", host, err, out)
		}
	}
	check := func(n int) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(wt, "runs.log"))
		if (err != nil && !os.IsNotExist(err)) || strings.Count(string(b), "prepared") != n {
			t.Fatalf("expected %d runs, got %q (%v)", n, b, err)
		}
	}
	for i, host := range []string{"claude", "codex", "gemini", "antigravity"} {
		p := map[string]any{"cwd": wt, "hook_event_name": "SessionStart", "source": "startup", "session_id": "abc123"}
		if host == "antigravity" {
			p = map[string]any{"cwd": wt, "hookEventName": "SessionStart", "conversationId": "ec33ebf9-0cba-4100-8142-c61503f6c587", "workspacePaths": []string{wt}}
		}
		valid, _ := json.Marshal(p)
		p["trusted"] = false
		denied, _ := json.Marshal(p)
		call("session-start", host, denied)
		delete(p, "trusted")
		if host == "antigravity" {
			p["workspacePaths"] = []string{wt, repo}
		} else {
			p["source"] = "resume"
		}
		other, _ := json.Marshal(p)
		call("session-start", host, other)
		check(i)
		call("session-start", host, valid)
		call("session-start", host, valid)
		check(i + 1)
	}
	cfgPath := filepath.Join(wt, "arboveil.toml")
	original, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, cfgPath, strings.Replace(string(original), "startup", "changed", 1))
	changed, _ := json.Marshal(map[string]any{"cwd": wt, "hook_event_name": "SessionStart", "source": "startup", "session_id": "another"})
	call("session-start", "codex", changed)
	check(4)
	for _, input := range []string{`{`, fmt.Sprintf(`{"cwd":%q}`, wt), fmt.Sprintf(`{"cwd":%q,"worktree_path":%q,"worktree_path":%q}`, wt, repo, wt), fmt.Sprintf(`{"cwd":%q,"worktree_path":%q,"hook_event_name":"SessionEnd"}`, wt, wt)} {
		cmd := exec.Command(bin, "--home", home, "hook", "worktree-remove")
		cmd.Dir = wt
		cmd.Stdin = bytes.NewReader([]byte(input))
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("worktree-remove %s: expected exit 0 fail-open, got %v (stderr=%s)", input, err, stderr.String())
		}
		if strings.TrimSpace(stdout.String()) != "" {
			t.Fatalf("worktree-remove %s: expected empty stdout, got %q", input, stdout.String())
		}
	}
	code, out, stderr := runCLI(t, bin, wt, home, "ls", "--all", "--json")
	var leases struct{ Count int }
	if code != 0 || json.Unmarshal([]byte(out), &leases) != nil || leases.Count != 1 {
		t.Fatal(out, stderr)
	}
	for _, name := range []string{"runs.log", ".gemini", ".claude", ".agents"} {
		if _, err := os.Stat(filepath.Join(repo, name)); !os.IsNotExist(err) {
			t.Fatalf("modified main: %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, ".codex", "hooks.json")); err != nil {
		t.Fatalf("expected Codex startup hook in main checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".codex")); err != nil {
		t.Fatalf("expected .codex directory in linked worktree so Codex loads the project hook layer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".codex", "hooks.json")); !os.IsNotExist(err) {
		t.Fatalf("must not write .codex/hooks.json inside linked worktree")
	}
	// Running Codex startup in main must not hydrate main because only the linked worktree was approved.
	mainCodexPayload, _ := json.Marshal(map[string]any{"cwd": repo, "hook_event_name": "SessionStart", "source": "startup", "session_id": "main-unapproved"})
	cmd := exec.Command(bin, "--home", home, "hook", "session-start", "codex")
	cmd.Dir = repo
	cmd.Stdin = bytes.NewReader(mainCodexPayload)
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("codex hook in unapproved main: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "runs.log")); !os.IsNotExist(err) {
		t.Fatalf("hydrated unapproved main checkout")
	}
}

// Codex ignores a linked worktree's .codex/hooks.json (ARBO-46), so inspect and doctor must
// report Codex state from the main checkout and never report a linked-worktree copy as configured.
func TestCodexStartupDoctorAndInspectInLinkedWorktree(t *testing.T) {
	bin, repo, home := buildTestBinary(t), t.TempDir(), t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, repo, home, "daemon", "stop") }()
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "codexdiag"
[proxy]
port = %d
[hooks]
post_hydrate = ["echo hydrated >> runs.log"]
`, pickFreePort(t)))
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "initial")

	wt1 := filepath.Join(t.TempDir(), "wt alpha")
	wt2 := filepath.Join(t.TempDir(), "wt beta")
	runGitClean(t, repo, "worktree", "add", "-b", "feat/alpha", wt1)
	runGitClean(t, repo, "worktree", "add", "-b", "feat/beta", wt2)
	schemas := loadAllSchemas(t)

	type startupRow struct {
		Host     string `json:"host"`
		Scope    string `json:"scope"`
		Path     string `json:"path"`
		State    string `json:"state"`
		Approved bool   `json:"local_approval"`
	}
	inspectCodex := func(dir string) startupRow {
		t.Helper()
		code, out, stderr := runCLI(t, bin, dir, home, "inspect", "--json")
		if code != 0 {
			t.Fatalf("inspect in %s failed: %s / %s", dir, out, stderr)
		}
		validateAgainstSchema(t, schemas, map[string]bool{}, "inspect.schema.json", out)
		var rep struct {
			StartupHooks []startupRow `json:"startup_hooks"`
		}
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatal(err)
		}
		for _, h := range rep.StartupHooks {
			if h.Host == "codex" {
				return h
			}
		}
		t.Fatalf("no codex startup entry in inspect output: %s", out)
		return startupRow{}
	}
	type doctorCheck struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Fix     string `json:"fix_command"`
	}
	doctorCodex := func(dir string) doctorCheck {
		t.Helper()
		code, out, stderr := runCLI(t, bin, dir, home, "doctor", "--json")
		if code != 0 {
			t.Fatalf("doctor in %s failed: %s / %s", dir, out, stderr)
		}
		validateAgainstSchema(t, schemas, map[string]bool{}, "doctor.schema.json", out)
		var rep struct {
			Checks []doctorCheck `json:"checks"`
		}
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatal(err)
		}
		for _, c := range rep.Checks {
			if c.Name == "startup_codex" {
				return c
			}
		}
		t.Fatalf("no startup_codex check in doctor output: %s", out)
		return doctorCheck{}
	}
	runCodexHook := func(dir, sessionID string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"cwd": dir, "hook_event_name": "SessionStart", "source": "startup", "session_id": sessionID})
		cmd := exec.Command(bin, "--home", home, "hook", "session-start", "codex")
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(payload)
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
			t.Fatalf("codex hook in %s: %v %s", dir, err, out)
		}
	}

	// 1. Linked worktree has .codex/hooks.json while main checkout does not.
	mustWriteFile(t, filepath.Join(wt1, ".codex", "hooks.json"), `{"hooks":{"SessionStart":[{"matcher":"^startup$","hooks":[{"type":"command","command":"arboveil hook session-start codex"}]}]}}`)
	if got := inspectCodex(wt1); got.Scope != "main" || got.State != "missing" || got.Approved {
		t.Fatalf("inspect reported linked-worktree codex hook as configured: %+v", got)
	}
	if chk := doctorCodex(wt1); chk.Status != "warn" || !strings.Contains(chk.Message, "Main checkout .codex/hooks.json: missing") || !strings.Contains(chk.Message, "ignored by Codex") || strings.Contains(chk.Message, "configured") {
		t.Fatalf("unexpected doctor check for ignored linked-worktree codex hook: %+v", chk)
	}
	if err := os.RemoveAll(filepath.Join(wt1, ".codex")); err != nil {
		t.Fatal(err)
	}

	// 2. Integrate codex startup in wt1 writes main/.codex/hooks.json and approves only wt1.
	code, out, stderr := runCLI(t, bin, wt1, home, "integrate", "--startup", "codex", "--json")
	if code != 0 {
		t.Fatalf("integrate --startup codex failed: %s / %s", out, stderr)
	}
	validateAgainstSchema(t, schemas, map[string]bool{}, "integrate.schema.json", out)
	if got := inspectCodex(wt1); got.Scope != "main" || got.State != "configured" || !got.Approved {
		t.Fatalf("expected wt1 configured+approved, got %+v", got)
	}
	if chk := doctorCodex(wt1); chk.Status != "ok" || !strings.Contains(chk.Message, "Main checkout .codex/hooks.json: configured, local approval=true") {
		t.Fatalf("expected doctor ok for approved wt1, got %+v", chk)
	}
	for _, unapproved := range []string{repo, wt2} {
		if got := inspectCodex(unapproved); got.Scope != "main" || got.State != "configured" || got.Approved {
			t.Fatalf("expected unapproved %s configured+unapproved, got %+v", unapproved, got)
		}
		if chk := doctorCodex(unapproved); chk.Status != "warn" || !strings.Contains(chk.Message, "local approval=false") {
			t.Fatalf("expected doctor warn for unapproved %s, got %+v", unapproved, chk)
		}
		runCodexHook(unapproved, "unapproved-"+filepath.Base(unapproved))
		if _, err := os.Stat(filepath.Join(unapproved, "runs.log")); !os.IsNotExist(err) {
			t.Fatalf("hydrated unapproved checkout %s", unapproved)
		}
	}
	runCodexHook(wt1, "wt1-s1")
	if b, err := os.ReadFile(filepath.Join(wt1, "runs.log")); err != nil || strings.Count(string(b), "hydrated") != 1 {
		t.Fatalf("expected wt1 hydrated once, got %q (%v)", b, err)
	}

	// 3. Approve wt2, then remove wt1: wt2 stays active and main/.codex/hooks.json remains until wt2 is removed too.
	code, out, stderr = runCLI(t, bin, wt2, home, "integrate", "--startup", "codex", "--json")
	if code != 0 {
		t.Fatalf("integrate --startup codex in wt2 failed: %s / %s", out, stderr)
	}
	validateAgainstSchema(t, schemas, map[string]bool{}, "integrate.schema.json", out)
	code, out, stderr = runCLI(t, bin, wt1, home, "integrate", "--remove-startup", "codex", "--json")
	if code != 0 {
		t.Fatalf("remove-startup codex in wt1 failed: %s / %s", out, stderr)
	}
	validateAgainstSchema(t, schemas, map[string]bool{}, "integrate.schema.json", out)
	if got := inspectCodex(wt1); got.State != "configured" || got.Approved {
		t.Fatalf("expected wt1 unapproved after remove, got %+v", got)
	}
	runCodexHook(wt2, "wt2-s1")
	if b, err := os.ReadFile(filepath.Join(wt2, "runs.log")); err != nil || strings.Count(string(b), "hydrated") != 1 {
		t.Fatalf("expected wt2 hydrated once after wt1 removal, got %q (%v)", b, err)
	}
	code, out, stderr = runCLI(t, bin, wt2, home, "integrate", "--remove-startup", "codex", "--json")
	if code != 0 {
		t.Fatalf("remove-startup codex in wt2 failed: %s / %s", out, stderr)
	}
	validateAgainstSchema(t, schemas, map[string]bool{}, "integrate.schema.json", out)
	if got := inspectCodex(wt2); got.State != "missing" || got.Approved {
		t.Fatalf("expected wt2 missing after last remove, got %+v", got)
	}
	if chk := doctorCodex(wt2); chk.Status != "ok" || !strings.Contains(chk.Message, "Main checkout .codex/hooks.json: missing") {
		t.Fatalf("expected doctor ok after full removal, got %+v", chk)
	}
}
