package cli_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Intent (ARBO-161 part 8): through the real binary, inspect and doctor
// --parallel report a stack's collisions, two worktrees hydrate against one
// shared service and each gets its own Compose project and bucket, while the
// main checkout's env file stays as it was.
func TestE2E_ComposeStackSharedByWorktrees(t *testing.T) {
	bin, schemas := buildTestBinary(t), loadAllSchemas(t)
	repo, home := t.TempDir(), t.TempDir()
	t.Cleanup(func() { _, _, _ = runCLI(t, bin, repo, home, "daemon", "stop", "--json") })
	stack, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stack.Close()

	compose, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "compose-stack", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const mainEnv = "AWS_ENDPOINT=http://127.0.0.1:9000\nAWS_BUCKET=uploads\n"
	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "compose.yaml"), string(compose))
	mustWriteFile(t, filepath.Join(repo, ".env"), mainEnv)
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "shop"
[proxy]
port = %d
[env]
files = [".env"]
[guard]
storage_isolate = true
[shared_services.pgsql]
ready = "tcp://%s"
start_cmd = "echo started>>started.txt && exit 1"
`, pickFreePort(t), stack.Addr()))
	runGitClean(t, repo, "add", "compose.yaml", "arboveil.toml")
	runGitClean(t, repo, "commit", "-m", "initial")

	run := func(dir, schema string, args ...string) string {
		t.Helper()
		code, out, errOut := runCLI(t, bin, dir, home, append(args, "--json")...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s %s", args, code, out, errOut)
		}
		validateAgainstSchema(t, schemas, nil, schema, out)
		return out
	}

	var inspected struct {
		Compose struct {
			Warnings []struct{ Rule, Target string }
		}
	}
	if err := json.Unmarshal([]byte(run(repo, "inspect.schema.json", "inspect")), &inspected); err != nil || len(inspected.Compose.Warnings) != 6 {
		t.Fatalf("inspect compose: %+v %v", inspected, err)
	}
	var doctor doctorJSONResult
	if err := json.Unmarshal([]byte(run(repo, "doctor.schema.json", "doctor", "--parallel")), &doctor); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range doctor.Checks {
		if strings.HasPrefix(c.Name, "parallel_compose_") {
			names = append(names, c.Name)
		}
	}
	want := []string{"parallel_compose_container_name", "parallel_compose_host_port", "parallel_compose_network_host", "parallel_compose_host_port", "parallel_compose_meilisearch_memory", "parallel_compose_volume_name"}
	if !slices.Equal(names, want) {
		t.Fatalf("doctor compose checks %v", names)
	}

	for _, branch := range []string{"one", "two"} {
		linked := filepath.Join(t.TempDir(), branch)
		runGitClean(t, repo, "worktree", "add", "-b", branch, linked)
		var hydrated struct {
			Worktree       struct{ Slug string }
			SharedServices []struct {
				Name    string
				Started bool
			} `json:"shared_services"`
		}
		if err := json.Unmarshal([]byte(run(linked, "hydrate.schema.json", "hydrate")), &hydrated); err != nil {
			t.Fatal(err)
		}
		if len(hydrated.SharedServices) != 1 || hydrated.SharedServices[0].Name != "pgsql" || hydrated.SharedServices[0].Started {
			t.Fatalf("shared services %+v", hydrated.SharedServices)
		}
		env, err := os.ReadFile(filepath.Join(linked, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		slug := hydrated.Worktree.Slug
		for _, line := range []string{"COMPOSE_PROJECT_NAME=shop_av_" + slug, "AWS_BUCKET=uploads-av-" + slug} {
			if !strings.Contains(string(env), line+"\n") {
				t.Fatalf("%s not in %s", line, env)
			}
		}
	}
	// The stack answered throughout, so it was never started.
	if _, err := os.Stat(filepath.Join(repo, "started.txt")); !os.IsNotExist(err) {
		t.Fatal("start_cmd ran against a stack that was up", err)
	}
	// A warm reuse still notices that the stack has stopped.
	linked := filepath.Join(t.TempDir(), "three")
	runGitClean(t, repo, "worktree", "add", "-b", "three", linked)
	run(linked, "hydrate.schema.json", "hydrate")
	stack.Close()
	code, out, _ := runCLI(t, bin, linked, home, "hydrate", "--json")
	if code == 0 || !strings.Contains(out, "SHARED_SERVICE_NOT_READY") {
		t.Fatalf("exit %d with the stack down: %s", code, out)
	}
	validateAgainstSchema(t, schemas, nil, "error.schema.json", out)
	if _, err := os.Stat(filepath.Join(repo, "started.txt")); err != nil {
		t.Fatal("start_cmd did not run in the main checkout", err)
	}
	if raw, err := os.ReadFile(filepath.Join(repo, ".env")); err != nil || string(raw) != mainEnv {
		t.Fatalf("main .env changed: %q %v", raw, err)
	}
}
