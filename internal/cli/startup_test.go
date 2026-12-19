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
	for _, name := range []string{"runs.log", ".codex", ".gemini", ".claude", ".agents"} {
		if _, err := os.Stat(filepath.Join(repo, name)); !os.IsNotExist(err) {
			t.Fatalf("modified main: %s", name)
		}
	}
}
