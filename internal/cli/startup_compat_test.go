package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/onboarding"
)

// The startup trust audit requires a disabled or missing handler to invalidate even a matching receipt.
func TestStartupSwitches(t *testing.T) {
	for _, tc := range []struct{ name, host, path, disabled, removed string }{
		{"Gemini off", "gemini", ".gemini/settings.json", `"hooksConfig":{"enabled":false}`, `{"hooks":{},"hooksConfig":{"enabled":false}}`},
		{"Gemini command", "gemini", ".gemini/settings.json", `"hooksConfig":{"disabled":["arboveil hook session-start gemini"]}`, `{"hooks":{},"hooksConfig":{"disabled":["arboveil hook session-start gemini"]}}`},
		{"Claude", "claude", ".claude/settings.json", `"disableAllHooks":true`, `{"hooks":{},"disableAllHooks":true}`},
		{"Antigravity", "antigravity", ".agents/hooks.json", `"arboveil-startup":{"enabled":false,"SessionStart":[{"type":"command","command":"arboveil hook session-start antigravity"}]}`, `{"format":{"Stop":[{"command":"npm run format"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, home := hostProject(t)
			wt, err := gitwt.Detect(repo)
			if err != nil {
				t.Fatal(err)
			}
			check := func(state, status string, approved bool) {
				t.Helper()
				var report struct {
					Startup []onboarding.Startup `json:"startup_hooks"`
				}
				out := hostCommand(t, repo, home, 0, "inspect", "--json")
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatal(err)
				}
				var got onboarding.Startup
				for _, h := range report.Startup {
					if h.Host == tc.host {
						got = h
					}
				}
				cfg, _ := onboarding.ApprovedStartup(wt, home, tc.host)
				if got.State != state || got.Approved != approved || (cfg != nil) != approved {
					t.Fatalf("want %s approval=%t, got %+v, runtime allowed=%t", state, approved, got, cfg != nil)
				}
				code, diag, raw := runDoctorJSON(t, repo, home)
				c := findDoctorCheck(t, diag.Checks, "startup_"+tc.host, raw)
				if code != 0 || c.Status != status || !strings.Contains(c.Message, tc.path+": "+state+",") {
					t.Fatalf("doctor: want %s %s, got %+v", state, status, c)
				}
			}
			path := filepath.Join(repo, tc.path)
			hostCommand(t, repo, home, 0, "integrate", "--startup="+tc.host)
			check("configured", "ok", true)
			installed := hostFile(t, path)
			mustWriteFile(t, path, `{}`)
			check("missing", "ok", false)
			disabled := strings.Replace(installed, "{", "{"+tc.disabled+",", 1)
			if tc.host == "antigravity" {
				disabled = `{"format":{"Stop":[{"command":"npm run format"}]},` + tc.disabled + `}`
			}
			mustWriteFile(t, path, disabled)
			hostCommand(t, repo, home, 0, "integrate", "--startup", tc.host)
			check("disabled", "warn", false)
			if hostFile(t, path) != disabled {
				t.Fatal("install rewrote disabled settings")
			}
			hostCommand(t, repo, home, 0, "integrate", "--remove-startup="+tc.host)
			removed := hostFile(t, path)
			var got, want any
			if json.Unmarshal([]byte(removed), &got) != nil || json.Unmarshal([]byte(tc.removed), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("want %s after removal, got %s", tc.removed, removed)
			}
			hostCommand(t, repo, home, 0, "integrate", "--remove-startup", tc.host)
			if hostFile(t, path) != removed {
				t.Fatal("second removal changed settings")
			}
			mustWriteFile(t, path, installed)
			check("configured", "warn", false)
		})
	}
}

// Antigravity configuration must be checked in full, not just up to the first owned handler.
func TestAntigravitySiblingConflict(t *testing.T) {
	repo, home := hostProject(t)
	path := filepath.Join(repo, ".agents/hooks.json")
	const owned = `"arboveil-startup":{"SessionStart":[{"type":"command","command":"arboveil hook session-start antigravity"}]}`
	const custom = `"custom":{"SessionStart":[{"command":"arboveil","args":["hydrate","--json"]}]}`
	for _, text := range []string{"{" + owned + "," + custom + "}", "{" + custom + "," + owned + "}"} {
		mustWriteFile(t, path, text)
		for _, flag := range []string{"--startup", "--remove-startup"} {
			out := hostCommand(t, repo, home, 1, "integrate", flag+"=gemini,antigravity", "--json")
			var refusal struct{ Code, Reason string }
			if json.Unmarshal([]byte(out), &refusal) != nil || refusal.Code != "INTEGRATION_CONFLICT" || !strings.Contains(refusal.Reason, "conflict: .agents/hooks.json") {
				t.Fatal(out)
			}
			if hostFile(t, path) != text {
				t.Fatal("changed conflicting settings")
			}
			for _, dir := range []string{filepath.Join(repo, ".gemini"), filepath.Join(home, "startup")} {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("partial install: %s: %v", dir, err)
				}
			}
		}
	}
}

// The flag compatibility fix must name the missing argument rather than suggesting a different operation.
func TestStartupMissingValues(t *testing.T) {
	repo, home := hostProject(t)
	for _, flag := range []string{"--startup", "--remove-startup", "--home"} {
		for _, suffix := range []string{"", "="} {
			out := hostCommand(t, repo, home, 1, "--json", "integrate", flag+suffix)
			var refusal struct{ Code, Reason string }
			if json.Unmarshal([]byte(out), &refusal) != nil || refusal.Code != "INVALID_FLAG" || !strings.HasPrefix(refusal.Reason, flag+" ") {
				t.Fatalf("missing %s: %s", flag+suffix, out)
			}
		}
	}
}

// Git passes arguments, not a host JSON payload. Leave stdin available to the next user command.
func TestPostCheckoutLeavesStdin(t *testing.T) {
	repo, home := hostProject(t)
	r := cli.NewRunner()
	const patch = "diff --git a/README.md b/README.md\n"
	in, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := io.WriteString(writer, patch); err != nil {
		writer.Close()
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	r.Cwd, r.HomeDir, r.IsTTY, r.Stdin, r.Stdout, r.Stderr = repo, home, false, in, &out, &stderr
	code := r.Run([]string{"hook", "post-checkout", "HEAD", "HEAD", "0", "--json"})
	remaining, err := io.ReadAll(in)
	if err != nil || string(remaining) != patch {
		t.Fatalf("Git event left %q on stdin: %v", remaining, err)
	}
	var result struct {
		OK, Skipped   bool
		Event, Reason string
	}
	if code != 0 || json.Unmarshal(out.Bytes(), &result) != nil || !result.OK || !result.Skipped || result.Event != "post-checkout" || result.Reason != "file checkout" {
		t.Fatalf("Git event: exit %d %s %s", code, out.String(), stderr.String())
	}
}
