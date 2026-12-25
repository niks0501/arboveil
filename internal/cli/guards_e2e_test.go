package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func runJSON(t *testing.T, bin, cwd, home string, want int, out any, args ...string) {
	t.Helper()
	code, stdout, stderr := runCLI(t, bin, cwd, home, append(args, "--json")...)
	if code != want {
		t.Fatalf("%v: code=%d want %d\n%s\n%s", args, code, want, stdout, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), out); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, stdout)
	}
}

type mergedPayload struct {
	OK     bool `json:"ok"`
	DryRun bool `json:"dry_run"`
	Merged []struct {
		Branch string `json:"branch"`
		Action string `json:"action"`
		Reason string `json:"reason"`
	} `json:"merged"`
}

func (p mergedPayload) byBranch() []string {
	var out []string
	for _, m := range p.Merged {
		out = append(out, m.Branch+": "+m.Action+" "+m.Reason)
	}
	slices.Sort(out)
	return out
}

// Intent: the smooth-parallel-worktrees ask, end to end - wt new continues a
// pushed branch and brings the listed ignored files, doctor explains a
// .worktreeinclude, the launcher guards refuse the wrong checkout, and clean
// --merged releases only finished work.
func TestE2E_ParallelWorktreeGuardsCopyAndMergedClean(t *testing.T) {
	bin := buildTestBinary(t)
	home := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), home, "daemon", "stop", "--json") }()

	repo := t.TempDir()
	origin := t.TempDir()
	runGitClean(t, origin, "init", "--bare", "-b", "main")
	runGitClean(t, repo, "init", "-b", "main")
	base := fmt.Sprintf("version = 2\nproject = \"guards\"\n\n[proxy]\nport = %d\n\n[database]\nmode = \"none\"\n\n[env]\nfiles = [\".env\"]\n", pickFreePort(t))
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), base)
	mustWriteFile(t, filepath.Join(repo, ".gitignore"), ".arboveil/\n.env\ncerts/\n")
	mustWriteFile(t, filepath.Join(repo, ".env"), "APP_NAME=guards\n")
	mustWriteFile(t, filepath.Join(repo, "certs", "dev.pem"), "certificate\n")
	mustWriteFile(t, filepath.Join(repo, ".worktreeinclude"), "# local files\n.env\ncerts/\n")
	runGitClean(t, repo, "add", "arboveil.toml", ".gitignore", ".worktreeinclude")
	runGitClean(t, repo, "commit", "-m", "initial")

	var doctor struct {
		Checks []struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Fix     string `json:"fix_command"`
		} `json:"checks"`
	}
	runJSON(t, bin, repo, home, 0, &doctor, "doctor")
	found := map[string]string{}
	for _, c := range doctor.Checks {
		found[c.Name] = c.Status + " " + c.Message + " | " + c.Fix
	}
	if got := found["worktreeinclude"]; !strings.Contains(got, `copy_files = [".env", "certs/"]`) {
		t.Fatalf("expected an import hint, got %q", got)
	}
	if got := found["copy_files_collision"]; !strings.HasPrefix(got, "warn .worktreeinclude matches .env,") {
		t.Fatalf("expected a collision warning, got %q", got)
	}

	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), base+"copy_files = [\"certs/\"]\n")
	runGitClean(t, repo, "commit", "-am", "copy certificates")
	runGitClean(t, repo, "remote", "add", "origin", origin)
	runGitClean(t, repo, "push", "origin", "main")
	runGitClean(t, repo, "switch", "-c", "pushed")
	mustWriteFile(t, filepath.Join(repo, "pushed.txt"), "from a teammate\n")
	runGitClean(t, repo, "add", "pushed.txt")
	runGitClean(t, repo, "commit", "-m", "pushed work")
	pushed := runGitClean(t, repo, "rev-parse", "HEAD")
	runGitClean(t, repo, "push", "origin", "pushed")
	runGitClean(t, repo, "switch", "main")
	runGitClean(t, repo, "branch", "-D", "pushed")

	paths := map[string]string{}
	for _, branch := range []string{"pushed", "done", "fresh", "wip", "dirty"} {
		var created struct {
			Path   string `json:"worktree_path"`
			Copied []struct {
				Path string `json:"path"`
			} `json:"copied_files"`
		}
		runJSON(t, bin, repo, home, 0, &created, "wt", "new", branch)
		if len(created.Copied) != 1 || created.Copied[0].Path != "certs/dev.pem" {
			t.Fatalf("%s: copied_files = %+v", branch, created.Copied)
		}
		paths[branch] = created.Path
	}
	if head := runGitClean(t, paths["pushed"], "rev-parse", "HEAD"); head != pushed {
		t.Fatalf("wt new pushed started at %s, want the pushed %s", head, pushed)
	}
	if up := runGitClean(t, paths["pushed"], "rev-parse", "--abbrev-ref", "@{u}"); up != "origin/pushed" {
		t.Fatalf("upstream = %q", up)
	}

	// Launcher guards.
	type refusal struct {
		Code    string `json:"code"`
		Details struct {
			FallbackSafe bool `json:"fallback_safe"`
		} `json:"details"`
	}
	guarded := []string{"--linked-only", "--expect-env", "LAUNCHER_WORKTREE", "status"}
	t.Setenv("LAUNCHER_WORKTREE", paths["done"])
	var ok struct {
		OK bool `json:"ok"`
	}
	runJSON(t, bin, paths["done"], home, 0, &ok, guarded...)
	for name, tc := range map[string]struct{ env, cwd, code string }{
		"main checkout":    {repo, repo, "NOT_LINKED_WORKTREE"},
		"another worktree": {paths["wip"], paths["done"], "EXPECT_ENV_MISMATCH"},
		"unset":            {"", paths["done"], "EXPECT_ENV_MISMATCH"},
		"relative":         {".", paths["done"], "EXPECT_ENV_MISMATCH"},
	} {
		t.Setenv("LAUNCHER_WORKTREE", tc.env)
		var got refusal
		runJSON(t, bin, tc.cwd, home, 1, &got, guarded...)
		if got.Code != tc.code || got.Details.FallbackSafe {
			t.Fatalf("%s: got %+v, want %s without fallback", name, got, tc.code)
		}
	}

	// Release only finished work.
	for _, branch := range []string{"done", "wip", "dirty"} {
		mustWriteFile(t, filepath.Join(paths[branch], branch+".txt"), branch)
		runGitClean(t, paths[branch], "add", branch+".txt")
		runGitClean(t, paths[branch], "commit", "-m", branch)
	}
	runGitClean(t, repo, "merge", "--no-ff", "--no-edit", "done")
	runGitClean(t, repo, "merge", "--no-ff", "--no-edit", "dirty")
	mustWriteFile(t, filepath.Join(paths["dirty"], "unsaved.txt"), "not committed")

	var refused refusal
	runJSON(t, bin, repo, home, 1, &refused, "clean", "--dry-run")
	if refused.Code != "INVALID_FLAG" {
		t.Fatalf("clean --dry-run alone: %+v", refused)
	}
	want := func(action string) []string {
		return []string{
			"dirty: skipped uncommitted changes",
			"done: " + action + " ",
			"fresh: skipped not merged into the default branch",
			"pushed: skipped not merged into the default branch",
			"wip: skipped not merged into the default branch",
		}
	}
	var preview, real, again mergedPayload
	runJSON(t, bin, repo, home, 0, &preview, "clean", "--merged", "--dry-run")
	if !preview.DryRun || !slices.Equal(preview.byBranch(), want("would_clean")) {
		t.Fatalf("dry run: %+v", preview)
	}
	runJSON(t, bin, repo, home, 0, &real, "clean", "--merged")
	if !real.OK || !slices.Equal(real.byBranch(), want("cleaned")) {
		t.Fatalf("clean --merged: %+v", real)
	}
	if _, err := os.Stat(filepath.Join(paths["done"], "done.txt")); err != nil {
		t.Fatalf("clean --merged must keep the checkout: %v", err)
	}
	runJSON(t, bin, repo, home, 0, &again, "clean", "--merged")
	if !slices.Contains(again.byBranch(), "done: skipped not hydrated") {
		t.Fatalf("second run: %+v", again)
	}
}

// Intent: the doctor warning for a dependency link that a "name/" rule leaves
// for git to commit.
func TestDoctorWarnsOnUnignoredDependencyLink(t *testing.T) {
	bin := buildTestBinary(t)
	home := t.TempDir()
	defer func() { _, _, _ = runCLI(t, bin, t.TempDir(), home, "daemon", "stop", "--json") }()
	repo := t.TempDir()
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), "version = 2\nproject = \"links\"\n[database]\nmode = \"none\"\n[deps]\npaths = [\"shared\"]\n")
	mustWriteFile(t, filepath.Join(repo, ".gitignore"), "shared/\n")
	target := t.TempDir()
	mustWriteFile(t, filepath.Join(target, "lib.js"), "module.exports = 1;\n")
	link := filepath.Join(repo, "shared")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v\n%s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	var doctor struct {
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"checks"`
	}
	_, stdout, _ := runCLI(t, bin, repo, home, "doctor", "--json")
	if err := json.Unmarshal([]byte(stdout), &doctor); err != nil {
		t.Fatal(err)
	}
	warned := false
	for _, c := range doctor.Checks {
		warned = warned || c.Name == "gitignore_links" && c.Status == "warn"
	}
	// Git for Windows walks a junction as a directory, so "shared/" covers it
	// there; elsewhere the link is a file to Git and the rule misses it.
	if want := runtime.GOOS != "windows"; warned != want {
		t.Fatalf("gitignore_links warned=%v, want %v", warned, want)
	}
}
