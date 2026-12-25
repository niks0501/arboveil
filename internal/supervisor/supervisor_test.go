package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// Verifies Win32 Job Objects / POSIX process groups terminate nested grandchild process trees on StopWorktree.
func TestSupervisorKillsNestedGrandchildProcessTree(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pids.json")

	// Parent spawns a detached-attempt child which spawns a grandchild holding a TCP listener.
	parentJS := `
const { spawn } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const child = spawn(process.execPath, [path.join(__dirname, "child.js")], {
  env: process.env,
  stdio: "inherit",
});
fs.writeFileSync(path.join(__dirname, "parent.pid"), String(process.pid));
child.on("exit", (code) => process.exit(code || 0));
`
	childJS := `
const { spawn } = require("node:child_process");
const path = require("node:path");
const grand = spawn(process.execPath, [path.join(__dirname, "grandchild.js")], {
  env: { ...process.env, CHILD_PID: String(process.pid) },
  stdio: "inherit",
});
grand.on("exit", (code) => process.exit(code || 0));
`
	grandJS := `
const http = require("node:http");
const fs = require("node:fs");
const path = require("node:path");
const port = Number(process.env.PORT);
const srv = http.createServer((req, res) => {
  res.writeHead(200);
  res.end("ok");
});
srv.listen(port, "127.0.0.1", () => {
  fs.writeFileSync(path.join(__dirname, "pids.json"), JSON.stringify({
    child_pid: Number(process.env.CHILD_PID),
    grandchild_pid: process.pid,
    port
  }));
  console.log("GRANDCHILD_READY:" + process.pid);
});
`
	for name, src := range map[string]string{
		"parent.js":     parentJS,
		"child.js":      childJS,
		"grandchild.js": grandJS,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mgr := NewManager(redact.NewMasker())
	defer mgr.StopAll()

	cfg := &config.Config{
		Version: 2,
		Project: "jobtest",
		Services: map[string]config.ServiceConfig{
			"tree": {
				Cmd:   "node parent.js",
				Ready: "http://127.0.0.1:${PORT}/",
				Route: "/",
			},
		},
	}

	statuses, err := mgr.StartWorktree(context.Background(), StartOptions{
		WorktreeKey:  dir,
		WorktreePath: dir,
		Project:      "jobtest",
		Slug:         "wt-tree",
		ProxyPort:    1355,
		Config:       cfg,
		Timeout:      15 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartWorktree failed: %v", err)
	}
	if len(statuses) != 1 || statuses[0].Status != "running" {
		t.Fatalf("unexpected status: %+v", statuses)
	}

	var pids struct {
		ChildPID      int `json:"child_pid"`
		GrandchildPID int `json:"grandchild_pid"`
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("pids.json not written: %v", err)
	}
	if err := json.Unmarshal(raw, &pids); err != nil {
		t.Fatal(err)
	}
	if !IsPIDAlive(pids.ChildPID) || !IsPIDAlive(pids.GrandchildPID) {
		t.Fatalf("expected child (%d) and grandchild (%d) alive before StopWorktree", pids.ChildPID, pids.GrandchildPID)
	}

	// Terminate the worktree Job Object / process group and verify ALL descendants die immediately.
	if err := mgr.StopWorktree(dir); err != nil {
		t.Fatalf("StopWorktree failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !IsPIDAlive(statuses[0].PID) && !IsPIDAlive(pids.ChildPID) && !IsPIDAlive(pids.GrandchildPID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("ZOMBIE PROCESS LEAK: parent(%d)=%v child(%d)=%v grandchild(%d)=%v still alive after StopWorktree",
		statuses[0].PID, IsPIDAlive(statuses[0].PID),
		pids.ChildPID, IsPIDAlive(pids.ChildPID),
		pids.GrandchildPID, IsPIDAlive(pids.GrandchildPID))
}

// Verifies fail-fast readiness probing returns crash output without waiting for the full timeout.
func TestSupervisorFailFastCrashReturnsStderrTail(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	dir := t.TempDir()
	mgr := NewManager(redact.NewMasker())
	defer mgr.StopAll()

	cfg := &config.Config{
		Version: 2,
		Project: "failfast",
		Services: map[string]config.ServiceConfig{
			"broken": {
				Cmd:   `node -e "console.error('FATAL_BOOT_EXPLOSION'); process.exit(42)"`,
				Ready: "http://127.0.0.1:${PORT}/health",
			},
		},
	}

	start := time.Now()
	_, err := mgr.StartWorktree(context.Background(), StartOptions{
		WorktreeKey:  dir,
		WorktreePath: dir,
		Project:      "failfast",
		Slug:         "wt-bad",
		ProxyPort:    1355,
		Config:       cfg,
		Timeout:      20 * time.Second,
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected error from crashing service")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("expected fail-fast (<5s), took %s", elapsed)
	}
	if !strings.Contains(err.Error(), "42") {
		t.Fatalf("expected exit code 42 in error, got: %v", err)
	}
}

// Intent (caller credentials only): a service of a project with a database gets the database variables
// its worktree was given, never those of the shell that started the daemon.
func TestServicesDoNotInheritDaemonDatabaseVars(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	t.Setenv("DIRECT_URL", "postgres://daemon-only")
	for _, key := range []string{"PGPASSWORD", "DB_PASSWORD", "MYSQL_PASSWORD", "MYSQL_PWD"} {
		t.Setenv(key, "daemon-only")
	}
	t.Setenv("ARBOVEIL_UNRELATED", "kept")
	dir := t.TempDir()
	script := `require('fs').writeFileSync('seen.tmp', [process.env.DIRECT_URL, process.env.ARBOVEIL_UNRELATED, process.env.DATABASE_URL, process.env.PGPASSWORD, process.env.DB_PASSWORD, process.env.MYSQL_PASSWORD, process.env.MYSQL_PWD].join(' '));
require('fs').renameSync('seen.tmp', 'seen.txt'); setInterval(()=>{}, 1000);`
	if err := os.WriteFile(filepath.Join(dir, "env.js"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(redact.NewMasker())
	defer mgr.StopAll()
	cfg := &config.Config{Version: 2, Project: "envs", Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DATABASE_URL"},
		Services: map[string]config.ServiceConfig{"env": {Cmd: "node env.js"}}}
	if _, err := mgr.StartWorktree(context.Background(), StartOptions{
		WorktreeKey: dir, WorktreePath: dir, Project: "envs", Slug: "wt", ProxyPort: 1355, Config: cfg,
		BaseEnv: map[string]string{"DATABASE_URL": "postgres://worktree"}, Timeout: 20 * time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		seen, err := os.ReadFile(filepath.Join(dir, "seen.txt"))
		if err == nil {
			if string(seen) != " kept postgres://worktree    " {
				t.Fatalf("service saw %q", seen)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the service did not report its environment")
		}
	}
}

// Intent (verified shadows): a service's env cannot swap the checked shadow address, which Prisma
// empties, for another.
func TestServiceCannotRedirectShadow(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(redact.NewMasker())
	defer mgr.StopAll()
	cfg := &config.Config{Version: 2, Project: "envs", Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DATABASE_URL"},
		Services: map[string]config.ServiceConfig{"env": {Cmd: "echo started>started.txt", Env: map[string]string{"SHADOW_DATABASE_URL": "postgres://127.0.0.1/shared"}}}}
	_, err := mgr.StartWorktree(context.Background(), StartOptions{
		WorktreeKey: dir, WorktreePath: dir, Project: "envs", Slug: "wt", ProxyPort: 1355, Config: cfg,
		BaseEnv: map[string]string{"SHADOW_DATABASE_URL": "postgres://127.0.0.1/shop_av_sh_wt"}, Timeout: 20 * time.Second,
	})
	var coded *aperr.Error
	if !errors.As(err, &coded) || coded.Code != "SHADOW_DB_UNVERIFIED" {
		t.Fatalf("start = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "started.txt")); !os.IsNotExist(err) {
		t.Fatalf("the service was launched: %v", err)
	}
}
