package onboarding

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/gitwt"
)

// Explicit setup must preflight every destination and preserve sibling settings through removal.
func TestStartupSettings(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	wt := &gitwt.Info{WorktreePath: repo, MainRepoPath: repo}
	write := func(path, body string) {
		t.Helper()
		path = filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repo, path))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const selection = "codex,claude,gemini,antigravity"
	for _, bad := range []string{`{"hooks":{},"hooks":{}}`, `{"hooks":{"SessionStart":[{"hooks":false}]}}`, `{"hooks":{"SessionStart":[{"hooks":[{"command":"arboveil hook session-start claude --custom","type":"command"}]}]}}`} {
		write(settings, bad)
		if _, err := ManageStartup(wt, home, "install", selection); err == nil {
			t.Fatal("accepted ambiguous settings")
		}
		if _, err := os.Stat(filepath.Join(repo, ".codex")); !os.IsNotExist(err) {
			t.Fatal("partial setup")
		}
	}
	write(settings, `{"permissions":{"allow":["Read"]},"hooks":{"SessionStart":[{"matcher":"","hooks":[{"type":"command","command":"arboveil hook session-start"}]}]}}`)
	write(".agents/hooks.json", `{"format":{"Stop":[{"type":"command","command":"npm run format"}]}}`)
	write(".gemini/settings.json", `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"arboveil hook session-start gemini"},{"type":"command","command":"echo hello"},{"type":"command","command":"arboveil hook session-start gemini"}]}]}}`)
	for i := range 2 {
		res, err := ManageStartup(wt, home, "install", selection)
		if err != nil || i == 1 && len(res.FilesWritten) > 0 {
			t.Fatal(res, err)
		}
	}
	for _, pair := range [][2]string{{settings, "session-start claude"}, {".gemini/settings.json", "session-start gemini"}, {".agents/hooks.json", "session-start antigravity"}, {".codex/hooks.json", "session-start codex"}} {
		b := read(pair[0])
		if bytes.Count(b, []byte("session-start")) != 1 || !bytes.Contains(b, []byte(pair[1])) {
			t.Fatal(string(b))
		}
	}
	for range 2 {
		if _, err := ManageStartup(wt, home, "remove", selection); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{settings, "Read"}, {".gemini/settings.json", "echo hello"}, {".agents/hooks.json", "npm run format"}} {
		b := read(pair[0])
		if bytes.Contains(b, []byte("session-start")) || !bytes.Contains(b, []byte(pair[1])) {
			t.Fatal(string(b))
		}
	}
}

// Codex ignores a linked worktree's .codex/hooks.json and executes the main checkout's copy
// with the linked worktree as cwd, so startup must manage main/.codex/hooks.json with per-worktree approval.
func TestCodexLinkedWorktreeUsesMainCheckoutWithPerWorktreeApproval(t *testing.T) {
	mainDir, home := t.TempDir(), t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(mainDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(mainDir, "arboveil.toml"), []byte("version = 2\nproject = \"codex-wt\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "add", "arboveil.toml")
	runGit(mainDir, "commit", "-m", "initial")

	wt1Dir := filepath.Join(t.TempDir(), "wt one")
	wt2Dir := filepath.Join(t.TempDir(), "wt two")
	runGit(mainDir, "worktree", "add", "-b", "feat/one", wt1Dir)
	runGit(mainDir, "worktree", "add", "-b", "feat/two", wt2Dir)

	mainWt, err := gitwt.Detect(mainDir)
	if err != nil {
		t.Fatal(err)
	}
	wt1, err := gitwt.Detect(wt1Dir)
	if err != nil {
		t.Fatal(err)
	}
	wt2, err := gitwt.Detect(wt2Dir)
	if err != nil {
		t.Fatal(err)
	}
	codexStatus := func(wt *gitwt.Info) Startup {
		t.Helper()
		for _, h := range StartupStatus(wt, home) {
			if h.Host == "codex" {
				return h
			}
		}
		t.Fatal("missing codex startup entry")
		return Startup{}
	}

	// A .codex/hooks.json only in the linked worktree must never report configured.
	wt1Codex := filepath.Join(wt1Dir, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(wt1Codex), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wt1Codex, []byte(`{"hooks":{"SessionStart":[{"matcher":"^startup$","hooks":[{"type":"command","command":"arboveil hook session-start codex"}]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if st := codexStatus(wt1); st.Scope != "main" || st.State != "missing" || st.Approved {
		t.Fatalf("linked-worktree-only .codex/hooks.json reported %+v", st)
	}
	if !IgnoredLinkedCodexHook(wt1) || IgnoredLinkedCodexHook(mainWt) || IgnoredLinkedCodexHook(wt2) {
		t.Fatalf("unexpected IgnoredLinkedCodexHook results: wt1=%t main=%t wt2=%t", IgnoredLinkedCodexHook(wt1), IgnoredLinkedCodexHook(mainWt), IgnoredLinkedCodexHook(wt2))
	}
	if cfg, _ := ApprovedStartup(wt1, home, "codex"); cfg != nil {
		t.Fatal("approved codex startup without main checkout hook")
	}
	if err := os.RemoveAll(filepath.Join(wt1Dir, ".codex")); err != nil {
		t.Fatal(err)
	}

	// Preflight must reject invalid main/.codex/hooks.json before writing any linked-worktree host file.
	mainCodex := filepath.Join(mainDir, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(mainCodex), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainCodex, []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"arboveil hook session-start codex --custom"}]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ManageStartup(wt1, home, "install", "claude,codex"); err == nil {
		t.Fatal("accepted conflicting main/.codex/hooks.json")
	}
	if _, err := os.Stat(filepath.Join(wt1Dir, ".claude")); !os.IsNotExist(err) {
		t.Fatal("partial setup wrote linked worktree .claude on main codex conflict")
	}
	// Put a sibling user hook in main/.codex/hooks.json to verify preservation through install and removal.
	if err := os.WriteFile(mainCodex, []byte(`{"hooks":{"SessionStart":[{"matcher":"^startup$","hooks":[{"type":"command","command":"echo sibling"}]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}

	// Installing Codex startup in wt1 writes main/.codex/hooks.json and approves only wt1.
	res, err := ManageStartup(wt1, home, "install", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.FilesWritten) != 1 || !gitwt.PathEqual(res.FilesWritten[0], mainCodex) {
		t.Fatalf("expected main .codex/hooks.json in FilesWritten, got %v", res.FilesWritten)
	}
	if _, err := os.Stat(filepath.Join(wt1Dir, ".codex")); err != nil {
		t.Fatalf("expected .codex directory in linked worktree so Codex loads the project hook layer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1Dir, ".codex", "hooks.json")); !os.IsNotExist(err) {
		t.Fatal("wrote .codex/hooks.json inside linked worktree")
	}
	if repeat, err := ManageStartup(wt1, home, "install", "codex"); err != nil || len(repeat.FilesWritten) != 0 {
		t.Fatalf("repeat install should be idempotent, got %+v err=%v", repeat, err)
	}
	if st := codexStatus(wt1); st.Scope != "main" || st.State != "configured" || !st.Approved {
		t.Fatalf("expected wt1 configured+approved, got %+v", st)
	}
	if st := codexStatus(mainWt); st.State != "configured" || st.Approved {
		t.Fatalf("expected main configured+unapproved, got %+v", st)
	}
	if st := codexStatus(wt2); st.State != "configured" || st.Approved {
		t.Fatalf("expected wt2 configured+unapproved, got %+v", st)
	}
	if cfg, _ := ApprovedStartup(wt1, home, "codex"); cfg == nil {
		t.Fatal("expected wt1 approved")
	}
	if cfg, _ := ApprovedStartup(mainWt, home, "codex"); cfg != nil {
		t.Fatal("main must not be approved by wt1 setup")
	}
	if cfg, _ := ApprovedStartup(wt2, home, "codex"); cfg != nil {
		t.Fatal("wt2 must not be approved by wt1 setup")
	}

	// Approving wt2 reuses main/.codex/hooks.json without rewriting it.
	res2, err := ManageStartup(wt2, home, "install", "codex")
	if err != nil || len(res2.FilesWritten) != 0 {
		t.Fatalf("wt2 install should reuse main hook, got %+v err=%v", res2, err)
	}
	if st := codexStatus(wt2); st.State != "configured" || !st.Approved {
		t.Fatalf("expected wt2 configured+approved, got %+v", st)
	}

	// Removing wt1 revokes wt1's approval while keeping main/.codex/hooks.json for wt2.
	rm1, err := ManageStartup(wt1, home, "remove", "codex")
	if err != nil || len(rm1.FilesWritten) != 0 {
		t.Fatalf("wt1 remove must preserve main hook while wt2 stays approved, got %+v err=%v", rm1, err)
	}
	if st := codexStatus(wt1); st.State != "configured" || st.Approved {
		t.Fatalf("expected wt1 unapproved after remove, got %+v", st)
	}
	if cfg, _ := ApprovedStartup(wt1, home, "codex"); cfg != nil {
		t.Fatal("wt1 must no longer be approved")
	}
	if st := codexStatus(wt2); st.State != "configured" || !st.Approved {
		t.Fatalf("expected wt2 to remain approved, got %+v", st)
	}
	if cfg, _ := ApprovedStartup(wt2, home, "codex"); cfg == nil {
		t.Fatal("wt2 must stay approved after wt1 removal")
	}

	// Removing wt2 (the last approved checkout) removes the Arboveil handler from main while preserving sibling hooks.
	rm2, err := ManageStartup(wt2, home, "remove", "codex")
	if err != nil || len(rm2.FilesWritten) != 1 || !gitwt.PathEqual(rm2.FilesWritten[0], mainCodex) {
		t.Fatalf("expected last remove to update main/.codex/hooks.json, got %+v err=%v", rm2, err)
	}
	b, err := os.ReadFile(mainCodex)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("session-start")) || !bytes.Contains(b, []byte("echo sibling")) {
		t.Fatalf("expected arboveil handler removed and sibling preserved, got %s", b)
	}
	if st := codexStatus(wt2); st.State != "missing" || st.Approved {
		t.Fatalf("expected wt2 missing+unapproved after last remove, got %+v", st)
	}
}
