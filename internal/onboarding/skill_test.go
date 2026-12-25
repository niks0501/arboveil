package onboarding

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The opt-in four-host lifecycle must preserve edits even on a later target.
func TestSkillLifecycle(t *testing.T) {
	home := filepath.Join(t.TempDir(), "agent home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(op, targets string, dry bool) *SkillReport {
		t.Helper()
		r, err := ManageSkill(home, op, targets, dry)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := run("install", "codex,gemini-cli", true); len(r.Copies) != 1 || r.Copies[0].Action != "install" {
		t.Fatal(r)
	}
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatalf("dry run: %v %v", files, err)
	}
	run("install", "all", false)
	run("install", "all", false)
	if r := run("status", "all", false); len(r.Copies) != 3 || !r.Shadow {
		t.Fatal(r)
	}
	paths := []string{".agents/skills/arboveil/SKILL.md", ".claude/skills/arboveil/SKILL.md", ".gemini/config/skills/arboveil/SKILL.md"}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(home, path))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	original := read(paths[0])
	edited := append(bytes.Clone(original), []byte("\nKeep my local rules.\n")...)
	if err := os.WriteFile(filepath.Join(home, paths[2]), edited, 0600); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"install", "update", "uninstall"} {
		if _, err := ManageSkill(home, op, "all", false); err == nil {
			t.Fatalf("%s accepted edited guide", op)
		}
		if !bytes.Equal(read(paths[2]), edited) || !bytes.Equal(read(paths[0]), original) || !bytes.Equal(read(paths[1]), original) {
			t.Fatal("partial write")
		}
	}
	run("uninstall", "gemini,claude", false)
	run("uninstall", "codex,claude", false)
	if r := run("status", "all", false); r.Shadow || r.Copies[0].State != "missing" || r.Copies[1].State != "missing" || r.Copies[2].State != "edited" {
		t.Fatal(r)
	}
}

// Scoped installation must not remove a second name for an owned file.
func TestSkillHardLink(t *testing.T) {
	home := t.TempDir()
	if _, err := ManageSkill(home, "install", "claude", false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, claudeSkill)
	if err := os.Link(path, filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Fatal(err)
	}
	if _, err := ManageSkill(home, "uninstall", "claude", false); err == nil {
		t.Fatal("accepted hard link")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// Named skill targets must not activate hooks or partly install before validation.
func TestSkillProject(t *testing.T) {
	repo := t.TempDir()
	settingsPath := filepath.Join(repo, settings)
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		t.Fatal(err)
	}
	before := []byte(`{"hooks":{"SessionStart":"custom"}}`)
	if err := os.WriteFile(settingsPath, before, 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"unknown", "claude"} {
		if _, err := Integrate(repo, []string{"gemini", bad}); err == nil {
			t.Fatal("accepted invalid target or settings")
		}
		if _, err := os.Stat(filepath.Join(repo, ".agents")); !os.IsNotExist(err) {
			t.Fatal("partial integration")
		}
	}
	for range 2 {
		r, err := Integrate(repo, []string{"codex", "gemini-cli", "antigravity", "claude-skill"})
		if err != nil || len(r.FilesWritten) != 3 {
			t.Fatalf("aliases: %v %v", r, err)
		}
	}
	if b, err := os.ReadFile(settingsPath); err != nil || !bytes.Equal(b, before) {
		t.Fatal("changed settings")
	}
	if err := os.WriteFile(filepath.Join(repo, claudeSkill), []byte("local guide"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Integrate(repo, []string{"claude-skill"}); err == nil {
		t.Fatal("overwrote local guide")
	}
}

// The opt-in guide upgrade must recognize shipped bytes, not just ownership markers.
func TestSkillUpgrade(t *testing.T) {
	for _, version := range []string{"1", "2", "3"} {
		t.Run(version, func(t *testing.T) {
			old, err := os.ReadFile("testdata/skill_v" + version + ".md")
			if err != nil {
				t.Fatal(err)
			}
			old = bytes.ReplaceAll(old, []byte("\r\n"), []byte("\n"))
			home := t.TempDir()
			write := func(path string, b []byte) {
				t.Helper()
				full := filepath.Join(home, path)
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(sharedSkill, old)
			r, err := ManageSkill(home, "status", "codex", false)
			if err != nil || r.Copies[0].State != "stale" || r.Copies[0].Version != version {
				t.Fatalf("status: %v %v", r, err)
			}
			if _, err := ManageSkill(home, "install", "codex", false); err == nil {
				t.Fatal("install overwrote stale guide")
			}
			if _, err := ManageSkill(home, "update", "codex", false); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(filepath.Join(home, sharedSkill))
			if !bytes.Equal(got, content) {
				t.Fatal("stale guide not replaced")
			}

			edited := append(bytes.Clone(old), []byte("\nMy rule.\n")...)
			write(claudeSkill, edited)
			if _, err := ManageSkill(home, "update", "claude", false); err == nil {
				t.Fatal("update accepted edited guide")
			}
			if got, _ := os.ReadFile(filepath.Join(home, claudeSkill)); !bytes.Equal(got, edited) {
				t.Fatal("edited guide changed")
			}
			repo := t.TempDir()
			project := filepath.Join(repo, sharedSkill)
			if err := os.MkdirAll(filepath.Dir(project), 0700); err != nil {
				t.Fatal(err)
			}
			for _, data := range [][]byte{edited, bytes.ReplaceAll(old, []byte("\n"), []byte("\r\n"))} {
				if err := os.WriteFile(project, data, 0600); err != nil {
					t.Fatal(err)
				}
				_, err := Integrate(repo, []string{"codex"})
				want := content
				if bytes.Equal(data, edited) {
					want = edited
					if err == nil {
						t.Fatal("accepted edited project guide")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(project); err != nil || !bytes.Equal(got, want) {
					t.Fatal("wrong project guide after integration")
				}
			}
		})
	}
}

// Intent: ARBO-42 part 2 - the guide and agreement carry the fallback contract.
func TestFallbackContract(t *testing.T) {
	home := t.TempDir()
	if _, err := ManageSkill(home, "install", "codex", false); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(filepath.Join(home, sharedSkill))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"skill": string(installed), "agreement": agentsWorkingAgreement} {
		for _, want := range []string{"fallback_safe", "LIVE_KEY_BLOCKED", "junction", "infinitary-load-axi", "infinitary-browser-axi", "infinitary-stops-axi", "wt new"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	for _, want := range []string{"Preflight", "Safety gate", "Claude Code", "Codex", "Gemini CLI", "Antigravity", "ask the user first", "<!-- managed by arboveil skill v4 -->", "parallel_config", "--compact", "--linked-only", "--expect-env", "gc --db", "--timeout", "--service", "--no-hydrate", "--since", "--grep", "--status", "--wait", "max_active_previews", "[shared_services", "branch-only", "unknown", "cleanup"} {
		if !strings.Contains(string(installed), want) {
			t.Errorf("skill lacks %q", want)
		}
	}
}

// Enforces the SKILL.md upgrade contract: the managed version marker matches guideVersion and every prior version fixture retains its LF SHA-256.
func TestSkillVersionAndFixtureHashes(t *testing.T) {
	current, err := strconv.Atoi(guideVersion)
	if err != nil || current < 1 {
		t.Fatalf("guideVersion %q must be a positive integer", guideVersion)
	}
	if bytes.Contains(content, []byte("\r")) {
		t.Fatal("embedded SKILL.md content must be LF-normalized without carriage returns")
	}
	markerRe := regexp.MustCompile(`<!-- managed by arboveil skill v([^> ]+) -->`)
	matches := markerRe.FindAllSubmatch(content, -1)
	if len(matches) != 1 || string(matches[0][1]) != guideVersion {
		t.Fatalf("embedded SKILL.md must carry exactly one managed version marker for v%s, found %d", guideVersion, len(matches))
	}
	if state, version := classify(content); state != "current" || version != guideVersion {
		t.Fatalf("classify(content) = (%q, %q), want (\"current\", %q)", state, version, guideVersion)
	}

	expectedFixtures := map[string]bool{}
	for v := 1; v < current; v++ {
		ver := strconv.Itoa(v)
		name := fmt.Sprintf("skill_v%d.md", v)
		expectedFixtures[name] = true
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatalf("missing retained prior-version fixture testdata/%s: %v", name, err)
		}
		lf := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		if bytes.Contains(lf, []byte("\r")) {
			t.Fatalf("testdata/%s contains stray carriage return", name)
		}
		fm := markerRe.FindAllSubmatch(lf, -1)
		if len(fm) != 1 || string(fm[0][1]) != ver {
			t.Fatalf("testdata/%s must carry managed version marker v%s", name, ver)
		}
		state, gotVersion := classify(lf)
		if state != "stale" || gotVersion != ver {
			t.Fatalf("testdata/%s (lf sha256 %s) classified as (%q, %q), want (\"stale\", %q); retain its LF SHA-256 in skill.go", name, digest(lf), state, gotVersion, ver)
		}
	}

	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatalf("read testdata: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "skill_v") && strings.HasSuffix(name, ".md") && !expectedFixtures[name] {
			t.Fatalf("unexpected fixture testdata/%s for guideVersion %s", name, guideVersion)
		}
	}
}
