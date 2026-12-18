package onboarding

import (
	"bytes"
	"os"
	"path/filepath"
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
