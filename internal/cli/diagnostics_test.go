package cli_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/cli"
)

// Agent diagnostics require one parseable failure document and a failing exit status.
func TestDoctorBrokenHook(t *testing.T) {
	root := t.TempDir()
	runGitClean(t, root, "init")
	mustWriteFile(t, filepath.Join(root, "arboveil.toml"), "version=2\nproject='doctor'\n")
	mustWriteFile(t, filepath.Join(root, ".claude", "settings.json"), `{"hooks":`)
	r := cli.NewRunner()
	r.Cwd = root
	r.HomeDir = t.TempDir()
	var buf bytes.Buffer
	r.Stdout = &buf
	code := r.Run([]string{"doctor", "--json"})
	var result struct {
		OK     bool
		Checks []struct{ Name, Status, Message string }
	}
	if e := json.Unmarshal(buf.Bytes(), &result); e != nil || result.OK || code != 1 {
		t.Fatalf("exit %d: %s", code, buf.String())
	}
	for _, check := range result.Checks {
		if check.Name == "hook_json" && check.Status == "fail" && check.Message == "unexpected end of JSON input" {
			return
		}
	}
	t.Fatalf("missing hook diagnosis: %s", buf.String())
}
