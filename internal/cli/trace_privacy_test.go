package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/cli"
	"github.com/niks0501/arboveil/internal/daemon"
)

// Preview request URLs containing daemon-known secrets, live-key patterns,
// or arbitrary query tokens must reach the upstream service unchanged while never escaping
// through `arboveil trace` (text or JSON) or `arboveil status` (text or JSON).
func TestTraceAndStatusHideRequestURLSecretsWhilePreservingUpstream(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node required for preview trace privacy test")
	}

	home := t.TempDir()
	root := t.TempDir()
	port := pickFreePort(t)

	runGitClean(t, root, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(root, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "tracepriv"

[proxy]
port = %d

[env]
files = [".env"]

[services.api]
cmd = "node server.js"
route = "/"
ready = "http://127.0.0.1:${PORT}/health"

[deps]
strategy = "none"
`, port))
	mustWriteFile(t, filepath.Join(root, ".env"), "API_TOKEN=env_secret_alpha_999\n")
	mustWriteFile(t, filepath.Join(root, "server.js"), `const fs = require('fs');
const http = require('http');
const server = http.createServer((req, res) => {
  if (req.url === '/health') {
    res.writeHead(200);
    return res.end('ok');
  }
  fs.appendFileSync('received.log', req.url + '\n');
  res.setHeader('X-Received-URL', req.url);
  if (req.url.startsWith('/boom')) {
    console.error('upstream boom for token=' + (process.env.API_TOKEN || ''));
    res.writeHead(500);
    return res.end('boom with ' + (process.env.API_TOKEN || ''));
  }
  res.writeHead(200);
  res.end('ok');
});
server.listen(Number(process.env.PORT), '127.0.0.1');
`)
	runGitClean(t, root, "add", "arboveil.toml", "server.js")
	runGitClean(t, root, "commit", "-m", "initial")

	d, err := daemon.Start(daemon.Options{HomeDir: home, ProxyPort: port, IdleTimeout: time.Minute})
	if err != nil {
		t.Fatalf("daemon.Start failed: %v", err)
	}
	defer d.Shutdown()

	runCmd := func(args ...string) (int, string, string) {
		t.Helper()
		r := cli.NewRunner()
		r.Cwd = root
		r.HomeDir = home
		var stdout, stderr bytes.Buffer
		r.Stdout = &stdout
		r.Stderr = &stderr
		code := r.Run(args)
		return code, stdout.String(), stderr.String()
	}

	code, upOut, upErr := runCmd("up", "--json")
	if code != 0 {
		t.Fatalf("up --json failed (exit %d): %s / %s", code, upOut, upErr)
	}
	var upRes struct {
		OK     bool   `json:"ok"`
		Origin string `json:"origin"`
	}
	if err := json.Unmarshal([]byte(upOut), &upRes); err != nil || !upRes.OK || upRes.Origin == "" {
		t.Fatalf("unexpected up --json output: %v\n%s", err, upOut)
	}

	sent := []struct {
		rawURI   string
		wantCode int
		wantPath string
	}{
		{
			rawURI:   "/ok?token=env_secret_alpha_999&code=opaque_oauth_code_123&page=2",
			wantCode: http.StatusOK,
			wantPath: "/ok?token=[REDACTED]&code=[REDACTED]&page=[REDACTED]",
		},
		{
			rawURI:   "/boom/env_secret_alpha_999?token=env_secret_alpha_999&api_key=unregistered_api_key_777&bare_secret_888",
			wantCode: http.StatusInternalServerError,
			wantPath: "/boom/[REDACTED]?token=[REDACTED]&api_key=[REDACTED]&[REDACTED]",
		},
		{
			rawURI:   "/boom/sk_live_path_token_123456?sig=hmac_sig_555",
			wantCode: http.StatusInternalServerError,
			wantPath: "/boom/[REDACTED]?sig=[REDACTED]",
		},
	}

	httpClient := localhostHTTPClient()
	for _, tc := range sent {
		resp, err := httpClient.Get(upRes.Origin + tc.rawURI)
		if err != nil {
			t.Fatalf("GET %s failed: %v", tc.rawURI, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.wantCode {
			t.Fatalf("GET %s status = %d, want %d", tc.rawURI, resp.StatusCode, tc.wantCode)
		}
		if gotHeader := resp.Header.Get("X-Received-URL"); gotHeader != tc.rawURI {
			t.Fatalf("upstream X-Received-URL = %q, want unmodified %q", gotHeader, tc.rawURI)
		}
	}

	// Verify the upstream process persisted every exact unmodified request URL.
	receivedBytes, err := os.ReadFile(filepath.Join(root, "received.log"))
	if err != nil {
		t.Fatalf("read upstream received.log: %v", err)
	}
	receivedLines := strings.Split(strings.TrimSpace(string(receivedBytes)), "\n")
	if len(receivedLines) != len(sent) {
		t.Fatalf("upstream received %d requests (%q), want %d", len(receivedLines), string(receivedBytes), len(sent))
	}
	for i, tc := range sent {
		if receivedLines[i] != tc.rawURI {
			t.Fatalf("upstream received.log[%d] = %q, want %q", i, receivedLines[i], tc.rawURI)
		}
	}

	forbidden := []string{
		"env_secret_alpha_999",
		"opaque_oauth_code_123",
		"unregistered_api_key_777",
		"bare_secret_888",
		"sk_live_path_token_123456",
		"hmac_sig_555",
	}
	assertNoSecrets := func(label, output string) {
		t.Helper()
		for _, secret := range forbidden {
			if strings.Contains(output, secret) {
				t.Fatalf("%s leaked secret %q:\n%s", label, secret, output)
			}
		}
	}

	// 1. `arboveil trace` (text)
	code, traceText, traceTextErr := runCmd("trace")
	if code != 0 {
		t.Fatalf("trace text failed (exit %d): %s / %s", code, traceText, traceTextErr)
	}
	assertNoSecrets("trace text", traceText+traceTextErr)
	for _, tc := range sent {
		if !strings.Contains(traceText, tc.wantPath) {
			t.Fatalf("trace text missing expected redacted path %q:\n%s", tc.wantPath, traceText)
		}
	}

	// 2. `arboveil trace --errors` (text)
	code, traceErrText, traceErrStderr := runCmd("trace", "--errors")
	if code != 0 {
		t.Fatalf("trace --errors text failed (exit %d): %s / %s", code, traceErrText, traceErrStderr)
	}
	assertNoSecrets("trace --errors text", traceErrText+traceErrStderr)
	for _, tc := range sent[1:] {
		if !strings.Contains(traceErrText, tc.wantPath) {
			t.Fatalf("trace --errors text missing expected redacted path %q:\n%s", tc.wantPath, traceErrText)
		}
	}

	// 3. `arboveil trace --json`
	code, traceJSON, traceJSONErr := runCmd("trace", "--json")
	if code != 0 {
		t.Fatalf("trace --json failed (exit %d): %s / %s", code, traceJSON, traceJSONErr)
	}
	assertNoSecrets("trace --json", traceJSON+traceJSONErr)
	var traceDoc struct {
		OK     bool `json:"ok"`
		Traces []struct {
			Path string `json:"path"`
		} `json:"traces"`
	}
	if err := json.Unmarshal([]byte(traceJSON), &traceDoc); err != nil || !traceDoc.OK || len(traceDoc.Traces) != len(sent) {
		t.Fatalf("unexpected trace --json payload: %v\n%s", err, traceJSON)
	}
	// Traces are newest-first.
	for i, tc := range sent {
		got := traceDoc.Traces[len(sent)-1-i].Path
		if got != tc.wantPath {
			t.Fatalf("trace --json entry %d path = %q, want %q", i, got, tc.wantPath)
		}
	}

	// 4. `arboveil status --json` (recent_5xx)
	code, statusJSON, statusJSONErr := runCmd("status", "--json")
	if code != 0 {
		t.Fatalf("status --json failed (exit %d): %s / %s", code, statusJSON, statusJSONErr)
	}
	assertNoSecrets("status --json", statusJSON+statusJSONErr)
	var statusDoc struct {
		OK        bool `json:"ok"`
		Recent5xx []struct {
			Path string `json:"path"`
		} `json:"recent_5xx"`
	}
	if err := json.Unmarshal([]byte(statusJSON), &statusDoc); err != nil || !statusDoc.OK || len(statusDoc.Recent5xx) != 2 {
		t.Fatalf("unexpected status --json payload: %v\n%s", err, statusJSON)
	}
	if statusDoc.Recent5xx[0].Path != sent[2].wantPath || statusDoc.Recent5xx[1].Path != sent[1].wantPath {
		t.Fatalf("unexpected status recent_5xx paths: %+v", statusDoc.Recent5xx)
	}

	// 5. `arboveil status` (text)
	code, statusText, statusTextErr := runCmd("status")
	if code != 0 {
		t.Fatalf("status text failed (exit %d): %s / %s", code, statusText, statusTextErr)
	}
	assertNoSecrets("status text", statusText+statusTextErr)

	// Validate JSON outputs against published schemas.
	schemas := loadAllSchemas(t)
	seen := map[string]bool{}
	validateAgainstSchema(t, schemas, seen, "trace.schema.json", traceJSON)
	validateAgainstSchema(t, schemas, seen, "status.schema.json", statusJSON)
}
