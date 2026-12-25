package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Intent (the v0.3 plan's lazy mail sink): a listener exists only for a
// mail_sink worktree in use, down and sleep close it and keep the inbox, the
// next use takes the same port back, and a port lost meanwhile is followed.

func mailWorktree(t *testing.T, mailSink bool) (*gitwt.Info, *config.Config) {
	t.Helper()
	main := t.TempDir()
	runGit(t, main, "init", "-b", "main")
	runGit(t, main, "config", "user.name", "t")
	runGit(t, main, "config", "user.email", "t@example.com")
	if err := os.WriteFile(filepath.Join(main, ".gitignore"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, main, "add", ".gitignore")
	runGit(t, main, "commit", "-m", "base")
	env := "SMTP_URL=smtps://user:secret@smtp.example.com:465\nSMTP_PORT=465\n"
	if err := os.WriteFile(filepath.Join(main, ".env"), []byte(env), 0600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "mail")
	runGit(t, main, "worktree", "add", "-b", "mail", linked)
	wt, err := gitwt.Detect(linked)
	if err != nil {
		t.Fatal(err)
	}
	return wt, &config.Config{Version: 2, Project: "mail",
		Env:      config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "copy-safe"},
		Deps:     config.DepsConfig{Strategy: "none"},
		Database: config.DatabaseConfig{Mode: "none"},
		Guard:    config.GuardConfig{MailSink: mailSink},
	}
}

func listening(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func down(t *testing.T, d *Daemon, wt *gitwt.Info) {
	t.Helper()
	body, _ := json.Marshal(worktreeOnlyReq{WorktreePath: wt.WorktreePath})
	rec := httptest.NewRecorder()
	d.handleDown(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/worktree/down", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("down: %d %s", rec.Code, rec.Body)
	}
}

func worktreeEnv(t *testing.T, wt *gitwt.Info) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(wt.WorktreePath, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return envfile.Parse(string(raw)).Map()
}

func TestMailSinkOffBindsNothing(t *testing.T) {
	d := limitedDaemon(t, "0")
	wt, cfg := mailWorktree(t, false)
	h := hydrateOK(t, d, wt, cfg, 0)
	if h.SMTPPort != 0 || d.sinkMgr.SMTPPort(wt.WorktreePath) != 0 {
		t.Fatalf("port = %d, listener on %d; want none", h.SMTPPort, d.sinkMgr.SMTPPort(wt.WorktreePath))
	}
	if v, set := h.MergedEnv["MAIL_PORT"]; set {
		t.Fatalf("MAIL_PORT = %q without a sink", v)
	}
	if got := worktreeEnv(t, wt)["SMTP_PORT"]; got != "465" {
		t.Fatalf("SMTP_PORT = %q, want the untouched 465", got)
	}
}

func TestMailSinkFollowsUse(t *testing.T) {
	home := t.TempDir()
	d, err := Start(Options{HomeDir: home, ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Shutdown() })
	wt, cfg := mailWorktree(t, true)
	port := hydrateOK(t, d, wt, cfg, 0).SMTPPort
	if !listening(port) {
		t.Fatal("no listener after hydrate")
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	if err := smtp.SendMail(addr, nil, "a@example.com", []string{"b@example.com"}, []byte("Subject: kept\r\n\r\nbody")); err != nil {
		t.Fatal(err)
	}

	down(t, d, wt)
	if listening(port) {
		t.Fatal("still listening after down")
	}
	if msgs := d.sinkMgr.ReadMessages(wt.WorktreePath); len(msgs) != 1 || msgs[0].Subject != "kept" {
		t.Fatalf("inbox after down = %+v", msgs)
	}
	if again := hydrateOK(t, d, wt, cfg, 0).SMTPPort; again != port || !listening(port) {
		t.Fatalf("hydrate after down took port %d, want %d listening", again, port)
	}

	d.Shutdown()
	d, err = Start(Options{HomeDir: home, ProxyPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	if listening(port) || d.sinkMgr.SMTPPort(wt.WorktreePath) != 0 {
		t.Fatal("a restarted daemon listens for a worktree nobody has used")
	}
	if again := hydrateOK(t, d, wt, cfg, 0).SMTPPort; again != port || !listening(port) {
		t.Fatalf("hydrate after restart took port %d, want %d listening", again, port)
	}

	cfg.Guard.MailSink = false
	hydrateOK(t, d, wt, cfg, 0)
	if rec, err := d.store.GetWorktree(wt.WorktreePath); err != nil || rec.SMTPPort != 0 {
		t.Fatalf("lease after mail_sink off = %+v, %v; want no port", rec, err)
	}
}

func TestMailSinkFollowsSleepWakeAndExec(t *testing.T) {
	d := limitedDaemon(t, "0")
	wt, cfg := mailWorktree(t, true)
	server := `require('node:http').createServer((req,res) => res.end(process.env.SMTP_URL))
.listen(Number(process.env.PORT), '127.0.0.1')`
	if err := os.WriteFile(filepath.Join(wt.WorktreePath, "server.js"), []byte(server), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Services = map[string]config.ServiceConfig{"web": {Cmd: "node server.js", Ready: "http://127.0.0.1:${PORT}/"}}
	port := hydrateOK(t, d, wt, cfg, 30).SMTPPort
	s := d.session(wt.WorktreePath)
	s.Lock()
	p := s.preview
	s.Unlock()
	visit := func() string {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = wt.Slug + ".mail.localhost"
		resp := httptest.NewRecorder()
		d.proxySrv.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("visit: %d %s", resp.Code, resp.Body)
		}
		return resp.Body.String()
	}
	url := func(port int) string { return "smtp://127.0.0.1:" + strconv.Itoa(port) }

	idlePreview(p)
	if listening(port) {
		t.Fatal("still listening while asleep")
	}
	if got := visit(); got != url(port) || !listening(port) {
		t.Fatalf("woken service sees %q, want %q listening", got, url(port))
	}

	// A command keeps the sink up through a sleep.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	hold, err := HoldExecIn(ctx, d.opts.HomeDir, "", ExecMail{wt.WorktreePath, port})
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Guard(supervisor.Owned{}); err != nil {
		t.Fatal(err)
	}
	idlePreview(p)
	if !listening(port) {
		t.Fatal("sleep closed the sink under a running command")
	}
	hold.Release()
	for deadline := time.Now().Add(5 * time.Second); listening(port); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still listening after the command ended")
		}
	}

	// Another program takes the port while the preview sleeps.
	taken, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	got := visit()
	moved := d.sinkMgr.SMTPPort(wt.WorktreePath)
	if moved == 0 || moved == port || got != url(moved) {
		t.Fatalf("woken service sees %q with the sink on %d (was %d)", got, moved, port)
	}
	if env := worktreeEnv(t, wt); env["SMTP_URL"] != url(moved) || env["SMTP_PORT"] != strconv.Itoa(moved) {
		t.Fatalf("env file = %v, want port %d", env, moved)
	}
	if strings.Contains(got, "secret") {
		t.Fatal("real mail credentials reached the worktree")
	}

	// A command whose port was taken is refused, not given a sink elsewhere.
	take := func(port int) net.Listener {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	idlePreview(p)
	held := take(moved)
	refused, err := HoldExecIn(ctx, d.opts.HomeDir, "", ExecMail{wt.WorktreePath, moved})
	if err == nil {
		refused.Release()
	}
	if err == nil || !strings.Contains(err.Error(), "LEASE_CHANGED") {
		t.Fatalf("hold on a taken port: %v", err)
	}

	// A hydrate moves the port of the sleeping preview, then the old one frees.
	next := hydrateOK(t, d, wt, cfg, 0).SMTPPort
	hold, err = HoldExecIn(ctx, d.opts.HomeDir, "", ExecMail{wt.WorktreePath, next})
	if err != nil {
		t.Fatal(err)
	}
	hold.Release()
	for deadline := time.Now().Add(5 * time.Second); listening(next); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still listening after the command ended")
		}
	}
	held.Close()
	if got := visit(); got != url(next) || worktreeEnv(t, wt)["SMTP_URL"] != url(next) {
		t.Fatalf("woken service sees %q and the file %q, want %q", got, worktreeEnv(t, wt)["SMTP_URL"], url(next))
	}

	// A wake that fails leaves nothing listening.
	idlePreview(p)
	if err := os.WriteFile(filepath.Join(wt.WorktreePath, "server.js"), []byte("process.exit(1)"), 0600); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = wt.Slug + ".mail.localhost"
	resp := httptest.NewRecorder()
	d.proxySrv.ServeHTTP(resp, req)
	if resp.Code == http.StatusOK || listening(next) {
		t.Fatalf("after a failed wake: status %d, listening %v", resp.Code, listening(next))
	}
}

// The main checkout's files are never rewritten, so its commands get the plain
// settings through their environment.
func TestMainCheckoutEnvironmentGetsPlainMail(t *testing.T) {
	env := map[string]string{"SMTP_URL": "smtps://smtp.example.com:465", "EMAIL_USE_TLS": "True"}
	cfg := &config.Config{Guard: config.GuardConfig{MailSink: true}}
	overlayEnv(env, cfg, &gitwt.Info{IsMain: true, WorktreePath: t.TempDir()}, &state.WorktreeRecord{SMTPPort: 41234}, "", "", "", "", "", nil)
	if env["EMAIL_USE_TLS"] != "False" || env["SMTP_URL"] != "smtp://127.0.0.1:41234" {
		t.Fatalf("main checkout environment = %v", env)
	}
}
