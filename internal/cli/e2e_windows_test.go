//go:build windows

package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Source: SCR-626 Careful review area (Win32 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE terminates entire grandchild tree even on abrupt daemon kill).
func TestE2E_WindowsJobObjectKillsGrandchildrenOnDaemonCrash(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}

	bin := buildTestBinary(t)
	homeDir := t.TempDir()
	repoDir := t.TempDir()
	proxyPort := pickFreePort(t)

	runGitClean(t, repoDir, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repoDir, "parent.js"), `
const { spawn } = require("node:child_process");
const path = require("node:path");
const c = spawn(process.execPath, [path.join(__dirname, "grand.js")], { env: process.env, stdio: "inherit" });
c.on("exit", (code) => process.exit(code || 0));
`)
	mustWriteFile(t, filepath.Join(repoDir, "grand.js"), `
const http = require("node:http");
const fs = require("node:fs");
const path = require("node:path");
const port = Number(process.env.PORT);
http.createServer((req, res) => { res.writeHead(200); res.end("ok"); }).listen(port, "127.0.0.1", () => {
  fs.writeFileSync(path.join(__dirname, "grand.pid"), String(process.pid));
});
`)
	mustWriteFile(t, filepath.Join(repoDir, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "crashjob"

[proxy]
port = %d

[services.tree]
cmd = "node parent.js"
ready = "http://127.0.0.1:${PORT}/"
route = "/"
`, proxyPort))
	runGitClean(t, repoDir, "add", ".")
	runGitClean(t, repoDir, "commit", "-m", "init")

	code, out, errOut := runCLI(t, bin, repoDir, homeDir, "up", "--json")
	if code != 0 {
		t.Fatalf("up failed: %s / %s", out, errOut)
	}
	var upResp struct {
		Services []struct {
			PID int `json:"pid"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(out), &upResp); err != nil || len(upResp.Services) != 1 {
		t.Fatalf("invalid up JSON: %v\n%s", err, out)
	}
	parentPID := upResp.Services[0].PID

	grandBytes, err := os.ReadFile(filepath.Join(repoDir, "grand.pid"))
	if err != nil {
		t.Fatalf("grand.pid missing: %v", err)
	}
	var grandPID int
	_, _ = fmt.Sscanf(string(grandBytes), "%d", &grandPID)
	if !supervisor.IsPIDAlive(parentPID) || !supervisor.IsPIDAlive(grandPID) {
		t.Fatalf("expected parent (%d) and grandchild (%d) alive before daemon kill", parentPID, grandPID)
	}

	meta, err := daemon.ReadMeta(homeDir)
	if err != nil {
		t.Fatalf("daemon.ReadMeta failed: %v", err)
	}
	proc, err := os.FindProcess(meta.PID)
	if err != nil {
		t.Fatalf("FindProcess(daemon %d) failed: %v", meta.PID, err)
	}
	// Hard-kill the daemon process without graceful shutdown; the Windows kernel MUST close the Job Object
	// and immediately kill both parent and grandchild via JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
	if err := proc.Kill(); err != nil {
		t.Fatalf("failed to kill daemon pid %d: %v", meta.PID, err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !supervisor.IsPIDAlive(parentPID) && !supervisor.IsPIDAlive(grandPID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE FAILED: parent(%d)=%v grandchild(%d)=%v survived daemon kill!",
		parentPID, supervisor.IsPIDAlive(parentPID), grandPID, supervisor.IsPIDAlive(grandPID))
}
