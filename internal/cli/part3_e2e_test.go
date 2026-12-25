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

	"github.com/niks0501/arboveil/internal/deps"
)

// Verifies quiet cross-platform hook subcommands no-op cleanly without arboveil.toml and hydrate/clean without stdout pollution when present.
func TestE2E_HookSubcommandsQuietAndClean(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json") }()

	// 1. Outside a git repository: exit 0 with empty stdout/stderr.
	nonGit := t.TempDir()
	for _, ev := range [][]string{{"session-start"}, {"worktree-remove"}, {"post-checkout", "000", "111", "1"}} {
		args := append([]string{"hook"}, ev...)
		code, out, errOut := runCLI(t, bin, nonGit, homeDir, args...)
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("hook %v outside git repo failed: code=%d stdout=%q stderr=%q", ev, code, out, errOut)
		}
	}

	// 2. Inside a git repository without arboveil.toml: exit 0 with empty stdout/stderr and no daemon started.
	repoNoCfg := t.TempDir()
	runGitClean(t, repoNoCfg, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoNoCfg, "README.md"), "plain repo\n")
	runGitClean(t, repoNoCfg, "add", "README.md")
	runGitClean(t, repoNoCfg, "commit", "-m", "init")
	for _, ev := range [][]string{{"session-start"}, {"worktree-remove"}, {"post-checkout", "000", "111", "1"}} {
		args := append([]string{"hook"}, ev...)
		code, out, errOut := runCLI(t, bin, repoNoCfg, homeDir, args...)
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("hook %v without arboveil.toml failed: code=%d stdout=%q stderr=%q", ev, code, out, errOut)
		}
	}
	if _, err := os.Stat(filepath.Join(homeDir, "daemon.json")); !os.IsNotExist(err) {
		t.Fatalf("hook without arboveil.toml must not start daemon")
	}

	// 3. Inside a git repository WITH arboveil.toml: file checkout (flag=0) skips, session-start hydrates quietly, worktree-remove reads stdin JSON and cleans quietly.
	repo := t.TempDir()
	proxyPort := pickFreePort(t)
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, ".env"), "APP_URL=http://localhost:3000\n")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "hookapp"

[proxy]
port = %d

[env]
files = [".env"]
rewrite = { APP_URL = "${ORIGIN}" }
`, proxyPort))
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "init")

	wtDir := filepath.Join(t.TempDir(), "wt-hook")
	runGitClean(t, repo, "worktree", "add", "-b", "feat/hooks", wtDir)

	// File checkout (flag=0) must skip hydration.
	code, out, errOut := runCLI(t, bin, wtDir, homeDir, "hook", "post-checkout", "aaa", "bbb", "0")
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("post-checkout flag=0 failed: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(wtDir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("post-checkout flag=0 should not hydrate .env")
	}

	// SessionStart hydrates quietly with zero stdout pollution.
	code, out, errOut = runCLI(t, bin, wtDir, homeDir, "hook", "session-start")
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("hook session-start failed: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	envBytes, err := os.ReadFile(filepath.Join(wtDir, ".env"))
	if err != nil || !strings.Contains(string(envBytes), fmt.Sprintf(".hookapp.localhost:%d", proxyPort)) {
		t.Fatalf("expected session-start to isolate .env with *.localhost origin, err=%v env:\n%s", err, string(envBytes))
	}

	// WorktreeRemove invoked from main repo cwd with Claude-style stdin JSON cleans wtDir quietly.
	stdinJSON, _ := json.Marshal(map[string]string{
		"cwd":           repo,
		"worktree_path": wtDir,
	})
	cmd := exec.Command(bin, "--cwd", repo, "--home", homeDir, "hook", "worktree-remove")
	cmd.Stdin = bytes.NewReader(stdinJSON)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook worktree-remove failed: %v stdout=%q stderr=%q", err, stdoutBuf.String(), stderrBuf.String())
	}
	if stdoutBuf.String() != "" || stderrBuf.String() != "" {
		t.Fatalf("expected zero stdout/stderr from hook worktree-remove, got stdout=%q stderr=%q", stdoutBuf.String(), stderrBuf.String())
	}

	code, lsOut, _ := runCLI(t, bin, repo, homeDir, "ls", "--json")
	if code != 0 {
		t.Fatalf("ls failed: %s", lsOut)
	}
	var lsRes struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(lsOut), &lsRes); err != nil || lsRes.Count != 0 {
		t.Fatalf("expected 0 active worktree leases after hook worktree-remove, got %s", lsOut)
	}
}

// Verifies integrate --harnesses git installs post-checkout and automatically hydrates new git worktrees on git worktree add.
func TestE2E_GitPostCheckoutAutoHydratesWorktree(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json") }()

	repo := t.TempDir()
	proxyPort := pickFreePort(t)
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, ".env"), "APP_URL=http://localhost:3000\n")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "githook"

[proxy]
port = %d

[env]
files = [".env"]
rewrite = { APP_URL = "${ORIGIN}" }
`, proxyPort))
	runGitClean(t, repo, "add", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "init")

	code, out, errOut := runCLI(t, bin, repo, homeDir, "integrate", "--harnesses", "git", "--json")
	if code != 0 {
		t.Fatalf("integrate --harnesses git failed: %s / %s", out, errOut)
	}

	// Run real `git worktree add` with arboveil binary directory on PATH and ARBOVEIL_HOME set.
	wtDir := filepath.Join(t.TempDir(), "wt-git-hook")
	cmd := exec.Command("git", "worktree", "add", "-b", "feat/git-auto", wtDir)
	cmd.Dir = repo
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "Path=") || strings.HasPrefix(kv, "ARBOVEIL_HOME=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	env = append(env, "ARBOVEIL_HOME="+homeDir)
	cmd.Env = env
	if gOut, gErr := cmd.CombinedOutput(); gErr != nil {
		t.Fatalf("git worktree add failed: %v\n%s", gErr, string(gOut))
	}

	envBytes, err := os.ReadFile(filepath.Join(wtDir, ".env"))
	if err != nil || !strings.Contains(string(envBytes), fmt.Sprintf(".githook.localhost:%d", proxyPort)) {
		t.Fatalf("expected git post-checkout hook to auto-hydrate .env, err=%v env:\n%s", err, string(envBytes))
	}
}

// Verifies arboveil wt new <branch> and arboveil wt rm <branch> [--force] safety guards and clean teardown.
func TestE2E_WorktreeLauncherGuardsAndTeardown(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() {
		_, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json")
		_ = deps.ClearReadOnlyTree(filepath.Join(homeDir, "deps"))
	}()

	bareDir := t.TempDir()
	runGitClean(t, bareDir, "init", "--bare", "-b", "main")

	sandbox := t.TempDir()
	repo := filepath.Join(sandbox, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	proxyPort := pickFreePort(t)

	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, ".env"), "APP_URL=http://localhost:3000\n")
	mustWriteFile(t, filepath.Join(repo, "package-lock.json"), `{"lockfileVersion":3}`)
	mustWriteFile(t, filepath.Join(repo, "node_modules", "demo", "index.js"), "module.exports = 1;\n")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "wtcli"

[proxy]
port = %d

[env]
files = [".env"]
rewrite = { APP_URL = "${ORIGIN}" }

[deps]
strategy = "hash-pool"
paths = ["node_modules"]
lockfiles = ["package-lock.json"]
`, proxyPort))
	mustWriteFile(t, filepath.Join(repo, ".gitignore"), ".env\nnode_modules/\n.arboveil/\n")
	runGitClean(t, repo, "add", "arboveil.toml", "package-lock.json", ".gitignore")
	runGitClean(t, repo, "commit", "-m", "init")
	runGitClean(t, repo, "remote", "add", "origin", bareDir)
	runGitClean(t, repo, "push", "-u", "origin", "main")

	// 1. wt new creates worktree and hydrates it automatically.
	code, out, errOut := runCLI(t, bin, repo, homeDir, "wt", "new", "feat/wt-test", "--json")
	if code != 0 {
		t.Fatalf("wt new failed: %s / %s", out, errOut)
	}
	var newRes struct {
		OK           bool   `json:"ok"`
		Created      bool   `json:"created"`
		Hydrated     bool   `json:"hydrated"`
		Branch       string `json:"branch"`
		WorktreePath string `json:"worktree_path"`
		Origin       string `json:"origin"`
		ProfileDir   string `json:"browser_profile_dir"`
	}
	if err := json.Unmarshal([]byte(out), &newRes); err != nil || !newRes.OK || !newRes.Created || !newRes.Hydrated || newRes.ProfileDir == "" {
		t.Fatalf("unexpected wt new JSON: err=%v raw=%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(newRes.WorktreePath, "node_modules", "demo", "index.js")); err != nil {
		t.Fatalf("expected hydrated node_modules in new worktree: %v", err)
	}

	// 2. Main checkout cannot be removed.
	code, out, _ = runCLI(t, bin, repo, homeDir, "wt", "rm", "main", "--json")
	if code == 0 || !strings.Contains(out, "WORKTREE_IS_MAIN") {
		t.Fatalf("expected WORKTREE_IS_MAIN error, got code=%d out=%s", code, out)
	}

	// 3. Uncommitted file blocks wt rm unless --force.
	mustWriteFile(t, filepath.Join(newRes.WorktreePath, "dirty.txt"), "uncommitted\n")
	code, out, _ = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/wt-test", "--json")
	if code == 0 || !strings.Contains(out, "WORKTREE_DIRTY") {
		t.Fatalf("expected WORKTREE_DIRTY error, got code=%d out=%s", code, out)
	}
	if _, err := os.Stat(newRes.WorktreePath); err != nil {
		t.Fatalf("worktree should not be deleted when dirty guard refuses: %v", err)
	}

	// 4. Unpushed commit blocks wt rm unless --force.
	runGitClean(t, newRes.WorktreePath, "add", "dirty.txt")
	runGitClean(t, newRes.WorktreePath, "commit", "-m", "feat commit")
	code, out, _ = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/wt-test", "--json")
	if code == 0 || !strings.Contains(out, "WORKTREE_UNPUSHED_COMMITS") {
		t.Fatalf("expected WORKTREE_UNPUSHED_COMMITS error, got code=%d out=%s", code, out)
	}
	if _, err := os.Stat(newRes.WorktreePath); err != nil {
		t.Fatalf("worktree should not be deleted when unpushed guard refuses: %v", err)
	}

	// 5. After pushing, wt rm cleanly tears down runtime state and removes the git worktree.
	runGitClean(t, newRes.WorktreePath, "push", "-u", "origin", "feat/wt-test")
	code, out, errOut = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/wt-test", "--json")
	if code != 0 {
		t.Fatalf("wt rm after push failed: %s / %s", out, errOut)
	}
	var rmRes struct {
		OK      bool `json:"ok"`
		Removed bool `json:"removed"`
	}
	if err := json.Unmarshal([]byte(out), &rmRes); err != nil || !rmRes.OK || !rmRes.Removed {
		t.Fatalf("unexpected wt rm JSON: err=%v raw=%s", err, out)
	}
	if _, err := os.Stat(newRes.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory %s removed after wt rm", newRes.WorktreePath)
	}

	// 6. --force removes a dirty worktree cleanly.
	code, out, errOut = runCLI(t, bin, repo, homeDir, "wt", "new", "feat/wt-force", "--json")
	if code != 0 {
		t.Fatalf("wt new feat/wt-force failed: %s / %s", out, errOut)
	}
	var forceNew struct {
		WorktreePath string `json:"worktree_path"`
	}
	_ = json.Unmarshal([]byte(out), &forceNew)
	mustWriteFile(t, filepath.Join(forceNew.WorktreePath, "scratch.txt"), "discard me\n")
	code, out, errOut = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/wt-force", "--force", "--json")
	if code != 0 {
		t.Fatalf("wt rm --force failed: %s / %s", out, errOut)
	}
	if _, err := os.Stat(forceNew.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s removed with --force", forceNew.WorktreePath)
	}
}

// Unforced wt rm must refuse before pre_clean hooks, daemon cleanup or removal when Git status cannot verify safety.
func TestE2E_WTRemoveRefusesOnFailedGitStatusCheck(t *testing.T) {
	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), homeDir, "daemon", "stop", "--json") }()

	bareDir := t.TempDir()
	runGitClean(t, bareDir, "init", "--bare", "-b", "main")

	sandbox := t.TempDir()
	repo := filepath.Join(sandbox, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	preCleanMarker := filepath.Join(sandbox, "pre_clean.marker")
	hookCmd := fmt.Sprintf(`echo ran >> "%s"`, preCleanMarker)
	proxyPort := pickFreePort(t)

	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, ".env"), "APP_URL=http://localhost:3000\n")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "wtguard"

[proxy]
port = %d

[env]
files = [".env"]
rewrite = { APP_URL = "${ORIGIN}" }

[guard]
mail_sink = true

[hooks]
pre_clean = [%q]
`, proxyPort, hookCmd))
	mustWriteFile(t, filepath.Join(repo, ".gitignore"), ".env\n.arboveil/\n")
	runGitClean(t, repo, "add", "arboveil.toml", ".gitignore")
	runGitClean(t, repo, "commit", "-m", "init")
	runGitClean(t, repo, "remote", "add", "origin", bareDir)
	runGitClean(t, repo, "push", "-u", "origin", "main")

	code, out, errOut := runCLI(t, bin, repo, homeDir, "wt", "new", "feat/status-fail", "--json")
	if code != 0 {
		t.Fatalf("wt new failed: %s / %s", out, errOut)
	}
	var created struct {
		OK           bool   `json:"ok"`
		Hydrated     bool   `json:"hydrated"`
		WorktreePath string `json:"worktree_path"`
		Origin       string `json:"origin"`
		SMTPPort     int    `json:"smtp_port"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || !created.OK || !created.Hydrated || created.Origin == "" || created.SMTPPort == 0 {
		t.Fatalf("unexpected wt new JSON: err=%v raw=%s", err, out)
	}

	localEditPath := filepath.Join(created.WorktreePath, "unsaved-work.txt")
	const localEditContent = "important uncommitted changes\n"
	mustWriteFile(t, localEditPath, localEditContent)

	// Corrupt the linked worktree's index so `git status --porcelain` fails while commit-history checks still succeed.
	gitFileBytes, err := os.ReadFile(filepath.Join(created.WorktreePath, ".git"))
	if err != nil {
		t.Fatalf("read worktree .git pointer: %v", err)
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(gitFileBytes)), "gitdir: ")
	if !ok || gitDir == "" {
		t.Fatalf("unexpected .git pointer: %q", string(gitFileBytes))
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(created.WorktreePath, gitDir)
	}
	mustWriteFile(t, filepath.Join(gitDir, "index"), "CORRUPT-INDEX")

	code, out, errOut = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/status-fail", "--json")
	if code == 0 {
		t.Fatalf("expected unforced wt rm to refuse on failed git status, got exit 0: out=%s err=%s", out, errOut)
	}
	var errEnv struct {
		OK         bool   `json:"ok"`
		Code       string `json:"code"`
		Reason     string `json:"reason"`
		FixCommand string `json:"fix_command"`
	}
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("expected JSON error envelope, got err=%v raw=%s", err, out)
	}
	if errEnv.OK || errEnv.Code != "WORKTREE_GIT_CHECK_FAILED" || errEnv.Reason == "" || !strings.Contains(errEnv.FixCommand, "--force") {
		t.Fatalf("unexpected error envelope: %+v", errEnv)
	}
	if _, err := os.Stat(preCleanMarker); !os.IsNotExist(err) {
		t.Fatalf("pre_clean hook ran despite failed git status refusal: err=%v", err)
	}
	gotEdit, err := os.ReadFile(localEditPath)
	if err != nil {
		t.Fatalf("local edits lost after refused wt rm: %v", err)
	}
	if string(gotEdit) != localEditContent {
		t.Fatalf("local edits modified after refused wt rm: got %q want %q", string(gotEdit), localEditContent)
	}
	if _, err := os.Stat(filepath.Join(created.WorktreePath, ".arboveil")); err != nil {
		t.Fatalf(".arboveil directory removed despite refused wt rm: %v", err)
	}

	code, out, errOut = runCLI(t, bin, created.WorktreePath, homeDir, "status", "--json")
	if code != 0 {
		t.Fatalf("status after refused wt rm failed: %s / %s", out, errOut)
	}
	var statusRes struct {
		OK       bool   `json:"ok"`
		Origin   string `json:"origin"`
		SMTPPort int    `json:"smtp_port"`
		Worktree struct {
			Branch       string `json:"branch"`
			WorktreePath string `json:"worktree_path"`
		} `json:"worktree"`
	}
	if err := json.Unmarshal([]byte(out), &statusRes); err != nil || !statusRes.OK || statusRes.Origin != created.Origin || statusRes.SMTPPort != created.SMTPPort || statusRes.Worktree.Branch != "feat/status-fail" {
		t.Fatalf("expected surviving lease in status --json (origin=%q smtp=%d), got err=%v raw=%s", created.Origin, created.SMTPPort, err, out)
	}

	code, out, errOut = runCLI(t, bin, repo, homeDir, "wt", "rm", "feat/status-fail", "--force", "--json")
	if code != 0 {
		t.Fatalf("wt rm --force failed: %s / %s", out, errOut)
	}
	if _, err := os.Stat(preCleanMarker); err != nil {
		t.Fatalf("expected pre_clean hook to run on forced removal: %v", err)
	}
	if _, err := os.Stat(created.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s removed with --force", created.WorktreePath)
	}
}
