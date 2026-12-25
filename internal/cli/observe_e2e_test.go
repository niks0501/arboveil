package cli_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A service that reports its failures on stdout, as many dev servers do.
const stdoutErrorService = `console.log('listening')
require('http').createServer((req, res) => {
  if (req.url.startsWith('/cart')) { console.log('Error: cart total failed'); res.statusCode = 500; return res.end('cart failed') }
  res.end('ok')
}).listen(Number(process.env.PORT), '127.0.0.1')
`

// Intent: the v0.3 debugging and triage commands an agent uses across parallel
// worktrees: compact and summary output, logs that outlive their service,
// filtered and waiting reads, file overlaps and migration warnings, and the
// fleet page that shows the same facts.
func TestE2E_DebugAndTriageAcrossWorktrees(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available in PATH")
	}
	bin := buildTestBinary(t)
	home, repo, linked, port := t.TempDir(), t.TempDir(), t.TempDir(), pickFreePort(t)
	one, two := filepath.Join(linked, "checkout"), filepath.Join(linked, "coupons")
	defer func() { _, _, _ = runCLI(t, bin, linked, home, "daemon", "stop", "--json") }()

	runGitClean(t, repo, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(repo, "server.js"), stdoutErrorService)
	mustWriteFile(t, filepath.Join(repo, "arboveil.toml"), fmt.Sprintf(`version = 2
project = "shop"
[proxy]
port = %d
[services.web]
cmd = "node server.js"
ready = "tcp://127.0.0.1:${PORT}"
[guard]
mail_sink = true
`, port))
	mustWriteFile(t, filepath.Join(repo, "checkout.js"), "total\n")
	mustWriteFile(t, filepath.Join(repo, "alembic", "versions", "a1.py"), "revision = 'a1'\ndown_revision = None\n")
	runGitClean(t, repo, "add", "-A")
	runGitClean(t, repo, "commit", "-m", "init")

	// Both branches commit a change to checkout.js and a second head after a1.
	for _, b := range []struct{ dir, branch, rev string }{{one, "checkout", "b2"}, {two, "coupons", "c3"}} {
		runGitClean(t, repo, "worktree", "add", "-b", b.branch, b.dir)
		mustWriteFile(t, filepath.Join(b.dir, "checkout.js"), "total "+b.branch+"\n")
		mustWriteFile(t, filepath.Join(b.dir, "alembic", "versions", b.rev+".py"), "revision: str = '"+b.rev+"'\ndown_revision: str = 'a1'\n")
		if b.branch == "coupons" {
			mustWriteFile(t, filepath.Join(b.dir, "cart", "total.js"), "coupon\n")
		}
		runGitClean(t, b.dir, "add", "-A")
		runGitClean(t, b.dir, "commit", "-m", b.branch)
	}
	// Uncommitted work counts as dirty and as changed.
	// A new directory is compared file by file.
	mustWriteFile(t, filepath.Join(one, "cart", "total.js"), "wip\n")

	schemas := loadAllSchemas(t)
	run := func(dir string, want any, schema string, args ...string) string {
		t.Helper()
		code, out, errOut := runCLI(t, bin, dir, home, args...)
		if code != 0 {
			t.Fatalf("%v: %s %s", args, out, errOut)
		}
		if schema != "" {
			validateAgainstSchema(t, schemas, nil, schema, out)
		}
		if want != nil {
			if err := json.Unmarshal([]byte(out), want); err != nil {
				t.Fatalf("%v: %v: %s", args, err, out)
			}
		}
		return out
	}
	get := func(host, path, body string) string {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fmt.Sprintf("%s:%d", host, port)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	run(one, nil, "up.schema.json", "up", "--json")
	run(two, nil, "up.schema.json", "up", "--json")

	type worktree struct {
		Slug, Branch  string
		Ahead, Behind int
		Dirty         bool
		Overlaps      []struct {
			Slug  string
			Paths []string
		}
	}
	var fleet struct{ Worktrees []worktree }
	run(repo, &fleet, "ls.schema.json", "ls", "--refresh", "--overlaps", "--json")
	byBranch := map[string]worktree{}
	for _, w := range fleet.Worktrees {
		byBranch[w.Branch] = w
	}
	mine, other := byBranch["checkout"], byBranch["coupons"]
	if mine.Ahead != 1 || mine.Behind != 0 || !mine.Dirty || other.Dirty {
		t.Fatalf("git counts: %+v %+v", mine, other)
	}
	if len(mine.Overlaps) != 1 || mine.Overlaps[0].Slug != other.Slug || strings.Join(mine.Overlaps[0].Paths, ",") != "cart/total.js,checkout.js" {
		t.Fatalf("overlaps: %+v", mine.Overlaps)
	}
	compact := run(repo, nil, "ls.schema.json", "ls", "--summary", "--compact")
	if strings.Count(compact, "\n") != 1 || !strings.Contains(compact, `"overlaps":1`) || strings.Contains(compact, "checkout.js") {
		t.Fatalf("compact summary: %s", compact)
	}

	var doctor struct {
		Checks []struct{ Name, Status, Message string }
	}
	_, out, _ := runCLI(t, bin, one, home, "doctor", "--parallel", "--json")
	if err := json.Unmarshal([]byte(out), &doctor); err != nil {
		t.Fatal(err, out)
	}
	warned := map[string]string{}
	for _, c := range doctor.Checks {
		if c.Status == "warn" {
			warned[c.Name] = c.Message
		}
	}
	if m := warned["parallel_migrations"]; !strings.Contains(m, mine.Slug) || !strings.Contains(m, other.Slug) {
		t.Fatalf("migration warning: %s", out)
	}
	if !strings.Contains(warned["parallel_alembic_heads"], "2 heads") {
		t.Fatalf("alembic heads: %s", out)
	}

	type traces struct {
		Count    int
		TimedOut bool `json:"timed_out"`
		Traces   []struct {
			Status      int
			StderrLines []string `json:"stderr_lines"`
		}
	}
	// A waiting read returns when the request it waits for arrives.
	host := mine.Slug + ".shop.localhost"
	requested := make(chan struct{})
	go func() {
		defer close(requested)
		time.Sleep(time.Second)
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/cart", port), nil)
		req.Host = fmt.Sprintf("%s:%d", host, port)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	var waited traces
	started := time.Now()
	run(one, &waited, "trace.schema.json", "trace", "--status", "5xx", "--path", "/cart", "--grep", "cart total", "--wait", "30s", "--json")
	took := time.Since(started)
	<-requested
	if waited.Count != 1 || waited.TimedOut || took < time.Second || took > 15*time.Second {
		t.Fatalf("wait took %s: %+v", took, waited)
	}
	if got := strings.Join(waited.Traces[0].StderrLines, ";"); got != "[stdout] Error: cart total failed" {
		t.Fatalf("stdout fallback: %q", got)
	}
	var none traces
	run(one, &none, "trace.schema.json", "trace", "--status", "404", "--wait", "1s", "--json")
	if none.Count != 0 || !none.TimedOut {
		t.Fatalf("unmet wait: %+v", none)
	}

	// A filtered listing leaves the messages it omits unread.
	for _, subject := range []string{"first", "second"} {
		get("127.0.0.1", "/_arboveil/inbox/shop/"+mine.Slug+"/webhook", `{"order":"`+subject+`"}`)
	}
	var inbox struct{ Count int }
	var status struct {
		Unread int `json:"inbox_unread"`
	}
	run(one, &inbox, "inbox.schema.json", "inbox", "--grep", "second", "--json")
	run(one, &status, "status.schema.json", "status", "--json")
	if inbox.Count != 1 || status.Unread != 2 {
		t.Fatalf("filtered inbox: %d messages, %d unread", inbox.Count, status.Unread)
	}

	page := get("localhost", "/", "")
	for _, want := range []string{"uncommitted changes", "1 ahead, 0 behind", "same files as " + other.Slug, "1 5xx", "(2 unread)", " MiB", `href="http://web.` + host} {
		if !strings.Contains(page, want) {
			t.Fatalf("fleet page lacks %q: %s", want, page)
		}
	}

	run(one, nil, "down.schema.json", "down", "--json")
	type logs struct {
		Lines []struct {
			Line   string
			Exited bool `json:"exited_session"`
		}
		Services []struct {
			Service    string
			ErrorLines int    `json:"error_lines"`
			LastError  string `json:"last_error"`
			Exited     bool   `json:"exited_session"`
		}
	}
	var kept logs
	run(one, &kept, "logs.schema.json", "logs", "web", "--grep", "cart", "--since", "5m", "--json")
	if len(kept.Lines) != 1 || kept.Lines[0].Line != "Error: cart total failed" || !kept.Lines[0].Exited {
		t.Fatalf("logs after down: %+v", kept.Lines)
	}
	var summary logs
	run(one, &summary, "logs.schema.json", "logs", "--summary", "--json")
	if len(summary.Services) != 1 || summary.Services[0].ErrorLines != 1 || summary.Services[0].LastError != "Error: cart total failed" || !summary.Services[0].Exited {
		t.Fatalf("summary after down: %+v", summary.Services)
	}
	if view := get("localhost", "/_arboveil/logs/shop/"+mine.Slug, ""); !strings.Contains(view, "Error: cart total failed") || !strings.Contains(view, "(ended)") {
		t.Fatalf("log page: %s", view)
	}

	// The next healthy start begins a clean log.
	run(one, nil, "up.schema.json", "up", "--json")
	var fresh logs
	run(one, &fresh, "logs.schema.json", "logs", "--grep", "cart", "--json")
	if len(fresh.Lines) != 0 {
		t.Fatalf("logs after a healthy start: %+v", fresh.Lines)
	}
}
