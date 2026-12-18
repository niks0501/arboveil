package onboarding

import (
	"bytes"
	"os"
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
