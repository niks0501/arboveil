package onboarding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Source: ARBO-4 F10 (integrate --harnesses claude merges existing .claude/settings.json, uses documented matcher/hooks shape, and does not hijack WorktreeCreate).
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
	for _, ev := range []string{"SessionStart", "WorktreeRemove"} {
		list, ok := hooks[ev].([]any)
		if !ok || len(list) != 1 {
			t.Fatalf("expected exactly 1 hook entry for %s, got %#v", ev, hooks[ev])
		}
		entry := list[0].(map[string]any)
		nested := entry["hooks"].([]any)
		first := nested[0].(map[string]any)
		if first["type"] != "command" {
			t.Fatalf("expected documented hook type=command, got %#v", first)
		}
	}
}
