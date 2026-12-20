package cli_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Parallel preflight must use the checkout's effective config, even under bypass,
// without changing the ordinary report or disclosing service values.
func TestDoctorParallel(t *testing.T) {
	bin, schemas := buildTestBinary(t), loadAllSchemas(t)
	root, home := t.TempDir(), t.TempDir()
	linked := filepath.Join(t.TempDir(), "feature checkout")
	runGitClean(t, root, "init")
	runGitClean(t, root, "commit", "--allow-empty", "-m", "initial")
	runGitClean(t, root, "worktree", "add", "--detach", linked)
	header := fmt.Sprintf("version=2\nproject='shop'\n[proxy]\nport=%d\n", pickFreePort(t))
	mustWriteFile(t, filepath.Join(root, "arboveil.toml"), header+fmt.Sprintf(`
[services.web]
cmd='node server.js --port="3000" --secret private-token'
ready='https://user:private-token@localhost:3000/health'
cwd='%s'
[services.api]
cmd='node "server files/app.js" --port 4000'
ready='tcp://[::1]:4000'
cwd='../private-token'
env={PORT='4000'}
`, root))
	t.Setenv("ARBOVEIL_DISABLE", "1")
	read := func(exit int, args ...string) doctorJSONResult {
		t.Helper()
		code, out, stderr := runCLI(t, bin, linked, home, append([]string{"doctor", "--json"}, args...)...)
		if code != exit {
			t.Fatalf("exit %d: %s %s", code, out, stderr)
		}
		validateAgainstSchema(t, schemas, nil, "doctor.schema.json", out)
		var result doctorJSONResult
		if err := json.Unmarshal([]byte(out), &result); err != nil || result.OK != (exit == 0) {
			t.Fatalf("%v: %s", err, out)
		}
		return result
	}
	normal := read(0)
	for _, c := range normal.Checks {
		if strings.HasPrefix(c.Name, "parallel_") {
			t.Fatal(c)
		}
	}
	if !strings.Contains(findDoctorCheck(t, normal.Checks, "health_history", "").Message, "bypassed=true") {
		t.Fatal("expected active bypass")
	}
	check := func(result doctorJSONResult, want ...string) {
		t.Helper()
		var got []string
		for _, c := range result.Checks {
			if !strings.HasPrefix(c.Name, "parallel_") {
				continue
			}
			if strings.ContainsAny(c.Message, `/\@`) || strings.Contains(c.Message, "private-token") || strings.Contains(c.Message, "server.js") {
				t.Fatal(c)
			}
			got = append(got, c.Name+":"+c.Status)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	result := read(0, "--parallel")
	check(result, "parallel_config:ok", "parallel_command_port:warn", "parallel_env_port:warn", "parallel_ready_port:warn", "parallel_cwd:warn", "parallel_command_port:warn", "parallel_ready_port:warn", "parallel_cwd:warn")
	if !slices.Equal(result.Checks[:len(normal.Checks)], normal.Checks) {
		t.Fatal("ordinary checks changed")
	}
	if code, out, _ := runCLI(t, bin, linked, home, "doctor", "--parallel"); code != 0 || !strings.Contains(out, "parallel_config") || !strings.Contains(out, "parallel_cwd") {
		t.Fatal(code, out)
	}
	explicit := filepath.Join(root, "alternative config.toml")
	physical, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(physical, "web assets")
	if runtime.GOOS == "windows" {
		inside = strings.ToUpper(inside)
	}
	mustWriteFile(t, explicit, header+fmt.Sprintf(`
[services.app]
cmd='node server.js'
ready='regex:listening http://localhost:3000'
cwd='%s'
[services.dev]
cmd='vite --port=${PORT}'
ready='http://localhost:${PORT}/health'
env={PORT='${PORT}'}
cwd='apps/../web assets'
[services.worker]
cmd='node -e "console.log(123) // --port 5000"'
ready='https://localhost.example.org:4000/'
env={PORT='${WORKER_PORT}'}
[services.other]
cmd='node index.js --port 3000suffix'
ready='http://127.0.0.2:8080/health'
`, inside))
	check(read(0, "--parallel", "--config", explicit), "parallel_config:ok", "parallel_ready_port:warn")
	mustWriteFile(t, filepath.Join(linked, "arboveil.toml"), "[services.invalid")
	check(read(1, "--parallel"), "parallel_config:warn")
}
