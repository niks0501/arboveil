package onboarding

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
)

// Verifies integrate --harnesses claude merges existing .claude/settings.json, updates to quiet arboveil hook subcommands, and does not hijack WorktreeCreate.
func TestIntegrateClaudeMergesExistingSettingsWithDocumentedShape(t *testing.T) {
	repoDir := t.TempDir()
	claudePath := filepath.Join(repoDir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{
  "permissions": { "allow": ["Read"] },
  "hooks": {
    "PreToolUse": [
      { "matcher": "Bash", "hooks": [{ "type": "command", "command": "echo existing" }] }
    ],
    "SessionStart": [
      { "matcher": "", "hooks": [{ "type": "command", "command": "arboveil hydrate --json >&2" }] }
    ]
  }
}`
	if err := os.WriteFile(claudePath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Integrate(repoDir, []string{"claude"}); err != nil {
		t.Fatalf("Integrate(claude) failed: %v", err)
	}
	// Run a second time to verify idempotency (no duplicate entries).
	if _, err := Integrate(repoDir, []string{"claude"}); err != nil {
		t.Fatalf("second Integrate(claude) failed: %v", err)
	}

	b, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("invalid merged settings.json: %v\n%s", err, string(b))
	}
	if _, ok := parsed["permissions"]; !ok {
		t.Fatalf("existing permissions key was clobbered:\n%s", string(b))
	}
	hooks := parsed["hooks"].(map[string]any)
	if _, ok := hooks["PreToolUse"]; !ok {
		t.Fatalf("existing PreToolUse hook was clobbered")
	}
	if _, hasCreate := hooks["WorktreeCreate"]; hasCreate {
		t.Fatalf("arboveil must not overwrite WorktreeCreate hook")
	}
	wantCmds := map[string]string{
		"SessionStart":   "arboveil hook session-start",
		"WorktreeRemove": "arboveil hook worktree-remove",
	}
	for ev, wantCmd := range wantCmds {
		list, ok := hooks[ev].([]any)
		if !ok || len(list) != 1 {
			t.Fatalf("expected exactly 1 hook entry for %s, got %#v", ev, hooks[ev])
		}
		entry := list[0].(map[string]any)
		nested := entry["hooks"].([]any)
		first := nested[0].(map[string]any)
		if first["type"] != "command" || first["command"] != wantCmd {
			t.Fatalf("expected %s hook command %q, got %#v", ev, wantCmd, first)
		}
	}
}

// Verifies integrate --harnesses pi generates a real Pi ExtensionAPI module that hooks session_start and registers tools/commands.
func TestIntegratePiExtensionExecutesHandlers(t *testing.T) {
	repoDir := t.TempDir()
	res, err := Integrate(repoDir, []string{"pi"})
	if err != nil {
		t.Fatalf("Integrate(pi) failed: %v", err)
	}
	if len(res.FilesWritten) != 1 || res.FilesWritten[0] != ".pi/extensions/arboveil.ts" {
		t.Fatalf("unexpected FilesWritten: %+v", res.FilesWritten)
	}
	piPath := filepath.Join(repoDir, ".pi", "extensions", "arboveil.ts")
	src, err := os.ReadFile(piPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "export default function") || !strings.Contains(string(src), "registerTool") {
		t.Fatalf("expected real ExtensionAPI default export and registerTool, got:\n%s", string(src))
	}

	// Execute the generated TypeScript module in Node (>=22.6 strips types natively) with a mock ExtensionAPI.
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}
	verOut, err := exec.Command(nodePath, "-v").Output()
	if err != nil {
		t.Skip("unable to check node version")
	}
	verParts := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(verOut)), "v"), ".")
	major, _ := strconv.Atoi(verParts[0])
	if major < 23 {
		t.Skipf("node %s lacks native TypeScript stripping", strings.TrimSpace(string(verOut)))
	}

	harness := `
import { pathToFileURL } from "node:url";
const mod = await import(pathToFileURL(process.argv[2]).href);
const events = new Map();
const tools = new Map();
const commands = new Map();
const execCalls = [];
const notifications = [];
const pi = {
  on(name, fn) { events.set(name, fn); },
  registerTool(spec) { tools.set(spec.name, spec); },
  registerCommand(name, spec) { commands.set(name, spec); },
  async exec(cmd, args, opts) {
    execCalls.push({ cmd, args, cwd: opts?.cwd });
    return { code: 0, stdout: JSON.stringify({ ok: true, cmd: args[0] }), stderr: "" };
  },
};
mod.default(pi);
const ctx = { cwd: process.argv[3], ui: { notify(msg, level) { notifications.push({ msg, level }); } } };
await events.get("session_start")({}, ctx);
const upRes = await tools.get("arboveil_up").execute("call-1", { restart: true }, undefined, undefined, ctx);
const stRes = await tools.get("arboveil_status").execute("call-2", {}, undefined, undefined, ctx);
await commands.get("arboveil").handler("doctor", ctx);
console.log(JSON.stringify({
  events: [...events.keys()],
  tools: [...tools.keys()],
  commands: [...commands.keys()],
  execCalls,
  upText: upRes.content[0].text,
  stText: stRes.content[0].text,
  notifications,
}));
`
	harnessPath := filepath.Join(t.TempDir(), "verify-pi.mjs")
	if err := os.WriteFile(harnessPath, []byte(harness), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nodePath, harnessPath, piPath, repoDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("executing .pi/extensions/arboveil.ts in Node failed: %v\n%s", err, string(out))
	}
	var got struct {
		Events   []string `json:"events"`
		Tools    []string `json:"tools"`
		Commands []string `json:"commands"`
		Execs    []struct {
			Cmd  string   `json:"cmd"`
			Args []string `json:"args"`
		} `json:"execCalls"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("invalid Node verification output: %v\n%s", err, string(out))
	}
	if len(got.Events) != 1 || got.Events[0] != "session_start" || len(got.Tools) < 4 || len(got.Commands) != 1 {
		t.Fatalf("unexpected Pi extension registrations: %+v", got)
	}
	if len(got.Execs) != 4 || got.Execs[0].Args[0] != "hook" || got.Execs[0].Args[1] != "session-start" {
		t.Fatalf("unexpected Pi exec invocations: %+v", got.Execs)
	}
}

// Verifies integrate --harnesses git installs an idempotent post-checkout hook while preserving existing hook logic.
func TestIntegrateGitPostCheckoutPreservesExistingHook(t *testing.T) {
	repoDir := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, string(out))
	}
	hooksDir := filepath.Join(repoDir, ".git", "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(hooksDir, "post-checkout")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho custom-hook\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := Integrate(repoDir, []string{"git"}); err != nil {
		t.Fatalf("Integrate(git) failed: %v", err)
	}
	if _, err := Integrate(repoDir, []string{"git"}); err != nil {
		t.Fatalf("second Integrate(git) failed: %v", err)
	}

	raw, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "echo custom-hook") {
		t.Fatalf("existing post-checkout hook was clobbered:\n%s", text)
	}
	if strings.Count(text, "arboveil hook post-checkout") != 1 {
		t.Fatalf("expected exactly 1 arboveil hook post-checkout block, got:\n%s", text)
	}

	rep, err := Inspect(repoDir, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	foundGit := false
	for _, h := range rep.DetectedHarnesses {
		if h == "git" {
			foundGit = true
		}
	}
	if !foundGit {
		t.Fatalf("expected Inspect to detect git harness, got %v", rep.DetectedHarnesses)
	}
}

// Verifies universal integration updates SKILL.md and AGENTS.md for idempotent up, status --json, browser_profile_dir, and wt new/rm.
func TestIntegrateUniversalDocumentsPhase2Workflow(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(repoDir, "AGENTS.md"), []byte("# Repo Rules\nKeep tests green.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Integrate(repoDir, []string{"universal"}); err != nil {
		t.Fatalf("Integrate(universal) failed: %v", err)
	}
	skillBytes, err := os.ReadFile(filepath.Join(repoDir, ".agents", "skills", "arboveil", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	agentsBytes, err := os.ReadFile(filepath.Join(repoDir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"status --json", "browser_profile_dir", "--restart", "wt new", "wt rm", "docs/schemas/", "error.schema.json", "https://github.com/niks0501/arboveil/tree/main/docs/schemas"} {
		if !strings.Contains(string(skillBytes), name) {
			t.Fatalf("SKILL.md missing %q", name)
		}
	}
	for _, name := range []string{"status --json", "browser_profile_dir", "--restart", "wt new", "wt rm"} {
		if !strings.Contains(string(agentsBytes), name) {
			t.Fatalf("AGENTS.md missing %q", name)
		}
	}
	if !strings.Contains(string(agentsBytes), "Keep tests green.") {
		t.Fatalf("AGENTS.md clobbered pre-existing rules:\n%s", string(agentsBytes))
	}
}

// Verifies Inspect discovers nested monorepo .env/lockfiles/services and emits questions only for genuine ambiguities.
func TestInspectMonorepoAndGenuineAmbiguities(t *testing.T) {
	// 1. Minimal repo with no .env, no lockfiles, and no DB emits 0 questions.
	emptyRepo := t.TempDir()
	rep, err := Inspect(emptyRepo, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Questions) != 0 {
		t.Fatalf("expected 0 questions for unambiguous repo without .env/deps/db, got %+v", rep.Questions)
	}

	// 2. Unambiguous single SQLite repo with existing golden file and no lockfiles skips database_mode & deps_strategy.
	clearRepo := t.TempDir()
	mustWrite(t, filepath.Join(clearRepo, "database", "golden.sqlite"), "sqlite")
	mustWrite(t, filepath.Join(clearRepo, ".env"), "DB_CONNECTION=sqlite\nDB_DATABASE=database/golden.sqlite\n")
	rep, err = Inspect(clearRepo, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if rep.SuggestedDatabase != "sqlite-backup" {
		t.Fatalf("expected sqlite-backup, got %q", rep.SuggestedDatabase)
	}
	for _, q := range rep.Questions {
		if q.ID == "database_mode" || q.ID == "deps_strategy" {
			t.Fatalf("did not expect unambiguous question %q in clearRepo, got %+v", q.ID, rep.Questions)
		}
	}

	// 3. Monorepo with nested apps/web and services/api discovers all .env files, lockfiles, services, and conflicting DB engines.
	mono := t.TempDir()
	mustWrite(t, filepath.Join(mono, "apps", "web", "package.json"), `{"name":"web","dependencies":{"next":"15.0.0"}}`)
	mustWrite(t, filepath.Join(mono, "apps", "web", "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n")
	mustWrite(t, filepath.Join(mono, "apps", "web", ".env"), "NEXT_PUBLIC_API=http://localhost:8000\nDB_CONNECTION=sqlite\n")
	mustWrite(t, filepath.Join(mono, "services", "api", "artisan"), "<?php\n")
	mustWrite(t, filepath.Join(mono, "services", "api", "composer.json"), `{"name":"acme/api"}`)
	mustWrite(t, filepath.Join(mono, "services", "api", "composer.lock"), `{}`)
	const secret = "sk_live_monorepo_secret_token_4242"
	mustWrite(t, filepath.Join(mono, "services", "api", ".env.example"), "DB_CONNECTION=mysql\nDB_DATABASE=app\nSTRIPE_KEY="+secret+"\n")
	// Files inside node_modules must be skipped.
	mustWrite(t, filepath.Join(mono, "apps", "web", "node_modules", "pkg", ".env"), "IGNORED=1\n")

	rep, err = Inspect(mono, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	rawJSON, _ := json.Marshal(rep)
	if strings.Contains(string(rawJSON), secret) {
		t.Fatalf("SECRET LEAKED in monorepo inspect JSON")
	}
	if len(rep.EnvFiles) != 2 {
		t.Fatalf("expected 2 monorepo env files, got %+v", rep.EnvFiles)
	}
	if len(rep.Lockfiles) != 2 || len(rep.DepPaths) != 2 {
		t.Fatalf("expected 2 nested lockfiles and 2 dep_paths, got lockfiles=%v dep_paths=%v", rep.Lockfiles, rep.DepPaths)
	}
	if rep.SuggestedServices["apps-web-web"].Cwd != "apps/web" || rep.SuggestedServices["services-api-api"].Cwd != "services/api" {
		t.Fatalf("expected nested service Cwd fields, got %+v", rep.SuggestedServices)
	}
	// Conflicting sqlite + mysql across monorepo packages must trigger database_mode ambiguity alongside deps_strategy and env_policy.
	if len(rep.Questions) != 3 {
		t.Fatalf("expected 3 genuine-ambiguity questions in conflicting monorepo, got %+v", rep.Questions)
	}

	// 4. Once arboveil.toml exists, Inspect returns 0 onboarding questions.
	mustWrite(t, filepath.Join(mono, "arboveil.toml"), "version = 2\nproject = \"mono\"\n")
	rep, err = Inspect(mono, redact.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.HasConfig || len(rep.Questions) != 0 {
		t.Fatalf("expected 0 questions when arboveil.toml already exists, got %+v", rep.Questions)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Intent: ARBO-42 part 2 review F1 - a repository holding the released agreement block upgrades in place.
func TestIntegrateUpgradesReleasedAgreement(t *testing.T) {
	repo := t.TempDir()
	old := "# Mine\n\n" + agentsStartMarker + "\n" + strings.TrimSpace(oldAgentsAgreement) + "\n" + agentsEndMarker + "\n"
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Integrate(repo, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
	if !strings.Contains(string(got), strings.TrimSpace(agentsWorkingAgreement)) || strings.Count(string(got), agentsStartMarker) != 1 || !strings.HasPrefix(string(got), "# Mine\n") {
		t.Fatalf("not upgraded in place: %s", got)
	}
	// A locally edited block is still refused.
	edited := strings.Replace(old, "idempotent", "mine", 1)
	os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte(edited), 0600)
	if _, err := Integrate(repo, []string{"codex"}); err == nil {
		t.Fatal("overwrote edited block")
	}
}
