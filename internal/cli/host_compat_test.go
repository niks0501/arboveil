package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/onboarding"
)

func hostCommand(t *testing.T, repo, home string, exit int, args ...string) string {
	t.Helper()
	r := cli.NewRunner()
	var out, stderr bytes.Buffer
	r.Cwd, r.Stdout, r.Stderr = repo, &out, &stderr
	if code := r.Run(append([]string{"--home", home}, args...)); code != exit {
		t.Fatalf("%v: exit %d: %s %s", args, code, out.String(), stderr.String())
	}
	return out.String()
}

func hostFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hostProject(t *testing.T) (string, string) {
	t.Helper()
	repo, home := t.TempDir(), t.TempDir()
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf("version=2\nproject='shop'\n[proxy]\nport=%d\n", pickFreePort(t)))
	return repo, home
}

// The v0.1.0 upsertMarkedBlock outputs must remain recognizable independently of the writer's constants.
func TestReleasedHostBlocks(t *testing.T) {
	for _, tc := range []struct{ fixture, path, target, label, prefix, suffix, upgrade string }{
		{"agents", "AGENTS.md", "codex", "agents-md", "# Team rules\r\n\r\n", "\r\nKeep our changelog.\r\n", "fallback_safe"},
		{"git", ".git/hooks/post-checkout", "git", "git", "#!/bin/sh\necho start\r\n", "echo finish\r\nexit 0", "ARBOVEIL_DISABLE"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			repo, home := hostProject(t)
			path := filepath.Join(repo, tc.path)
			old := hostFile(t, "../onboarding/testdata/"+tc.fixture+"_v0.1.0.txt")
			old = strings.ReplaceAll(strings.ReplaceAll(old, "\r\n", "\n"), "\n", "\r\n")
			check := func(want bool) {
				t.Helper()
				var report struct {
					Detected []string `json:"detected_harnesses"`
				}
				out := hostCommand(t, repo, home, 0, "inspect", "--json")
				if err := json.Unmarshal([]byte(out), &report); err != nil || slices.Contains(report.Detected, tc.label) != want {
					t.Fatalf("inspect: want %s present=%t, got %v (%v)", tc.label, want, report.Detected, err)
				}
				code, diag, raw := runDoctorJSON(t, repo, home)
				c := findDoctorCheck(t, diag.Checks, "harnesses", raw)
				if code != 0 || (c.Status == "ok" && strings.Contains(c.Message, tc.label)) != want {
					t.Fatalf("doctor: exit %d, want %s present=%t, got %+v", code, tc.label, want, c)
				}
			}
			for _, edited := range []string{
				strings.Replace(old, "\r\n", "\r\n# local rule\r\n", 1),
				old + old,
				"example: " + old,
				strings.TrimSuffix(old, "\r\n") + " changed\r\n",
			} {
				before := tc.prefix + edited + tc.suffix
				mustWriteFile(t, path, before)
				check(false)
				var refusal struct{ Code string }
				out := hostCommand(t, repo, home, 1, "integrate", "--harnesses="+tc.target, "--json")
				if json.Unmarshal([]byte(out), &refusal) != nil || refusal.Code != "INTEGRATION_CONFLICT" || hostFile(t, path) != before {
					t.Fatalf("edited block was not protected: %s", out)
				}
			}
			mustWriteFile(t, path, tc.prefix+old+tc.suffix)
			check(true)
			hostCommand(t, repo, home, 0, "integrate", "--harnesses", tc.target)
			got := hostFile(t, path)
			if !strings.HasPrefix(got, tc.prefix) || !strings.HasSuffix(got, tc.suffix) || !strings.Contains(got, tc.upgrade) || strings.Count(got, "arboveil:start") != 1 {
				t.Fatalf("upgrade failed to preserve surrounding bytes: %q", got)
			}
			hostCommand(t, repo, home, 0, "integrate", "--harnesses="+tc.target)
			if hostFile(t, path) != got {
				t.Fatal("repeat upgrade changed file")
			}
			check(true)
		})
	}
}

// The guide upgrade audit requires doctor to report both project copies in a stable order before integration.
func TestProjectGuideWarnings(t *testing.T) {
	repo, home := hostProject(t)
	old := strings.ReplaceAll(hostFile(t, "../onboarding/testdata/skill_v3.md"), "\r\n", "\n")
	const shared, claude = ".agents/skills/arboveil/SKILL.md", ".claude/skills/arboveil/SKILL.md"
	mustWriteFile(t, filepath.Join(repo, shared), strings.ReplaceAll(old, "\n", "\r\n"))
	mustWriteFile(t, filepath.Join(repo, claude), old+"\nKeep this local rule.\n")
	check := func(want ...string) {
		t.Helper()
		code, diag, _ := runDoctorJSON(t, repo, home)
		var warnings []string
		for _, c := range diag.Checks {
			if c.Name == "project_skill" && c.Status == "warn" {
				warnings = append(warnings, c.Message)
			}
		}
		if code != 0 || !slices.Equal(warnings, want) {
			t.Fatalf("want %v, got %v: exit %d", want, warnings, code)
		}
	}
	check(shared+": stale", claude+": edited")
	hostCommand(t, repo, home, 0, "integrate", "--harnesses=codex")
	check(claude + ": edited")
}

// The skill CLI contract requires filtered reports to account for the unselected destination too.
func TestSkillScopeAndShadow(t *testing.T) {
	repo, home, override := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", repo)
	t.Setenv("USERPROFILE", repo)
	for _, help := range []string{"-h", "--help", "help"} {
		out := hostCommand(t, repo, home, 0, "skill", help)
		if !strings.Contains(out, "arboveil skill") || !strings.Contains(out, "--user-home") {
			t.Fatalf("skill %s: %s", help, out)
		}
	}
	skill := func(op string, flags ...string) onboarding.SkillReport {
		t.Helper()
		out := hostCommand(t, repo, home, 0, append([]string{"skill", op, "--global", "--json"}, flags...)...)
		var report onboarding.SkillReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	const native = ".gemini/config/skills/arboveil/SKILL.md"
	old := strings.ReplaceAll(hostFile(t, "../onboarding/testdata/skill_v3.md"), "\r\n", "\n")
	mustWriteFile(t, filepath.Join(home, native), old)
	skill("install", "--targets=codex")
	skill("install", "--targets", "codex", "--user-home="+override)
	if got := skill("status", "--targets=antigravity"); !got.Shadow || len(got.Copies) != 1 || got.Copies[0].State != "stale" {
		t.Fatal(got)
	}
	skill("update", "--targets=antigravity")
	full := skill("status")
	if !full.Shadow || len(full.Copies) != 3 {
		t.Fatal(full)
	}
	for target, path := range map[string]string{"codex": ".agents/skills/arboveil/SKILL.md", "antigravity": native} {
		got := skill("status", "--targets", target)
		if got.Shadow != full.Shadow || len(got.Copies) != 1 || got.Copies[0].Path != filepath.Join(home, path) || got.Copies[0].State != "current" {
			t.Fatal(got)
		}
	}
	other := skill("status", "--targets=codex", "--home="+override)
	if other.Shadow || len(other.Copies) != 1 || other.Copies[0].State != "current" || other.Copies[0].Path != filepath.Join(override, ".agents/skills/arboveil/SKILL.md") {
		t.Fatal(other)
	}
	skill("uninstall", "--targets=antigravity", "--user-home", home)
	if got := skill("status", "--targets=codex"); got.Shadow || len(got.Copies) != 1 || got.Copies[0].State != "current" {
		t.Fatal(got)
	}
}
