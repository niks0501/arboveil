package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/sink"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Client communicates with the local on-demand arboveil daemon over its authenticated loopback control API.
type Client struct {
	meta       Meta
	homeDir    string
	http       *http.Client
	rpcTimeout time.Duration
}

// HealthInfo describes a running daemon's health response.
type HealthInfo struct {
	OK               bool   `json:"ok"`
	PID              int    `json:"pid"`
	ProxyPort        int    `json:"proxy_port"`
	ControlAddr      string `json:"control_addr"`
	RunningWorktrees int    `json:"running_worktrees"`
	ActiveRoutes     int    `json:"active_routes"`
	StartedAt        string `json:"started_at"`
}

// Connect returns a Client connected to an already-running daemon if healthy.
func Connect(homeDir string) (*Client, *HealthInfo, error) {
	meta, err := ReadMeta(homeDir)
	if err != nil {
		return nil, nil, err
	}
	c := &Client{
		meta:    *meta,
		homeDir: homeDir,
		// Per-call contexts enforce timeouts so multi-service `up` is never cut off at a fixed 60s ceiling.
		http: &http.Client{Timeout: 0},
	}
	h, err := c.Health()
	if err != nil {
		return nil, nil, err
	}
	return c, h, nil
}

// EnsureRunning returns a connected Client, lazily spawning a single local daemon serialized across
// concurrent CLI invocations via an atomic lockfile.
func EnsureRunning(homeDir string, proxyPort int) (*Client, error) {
	if c, _, err := Connect(homeDir); err == nil {
		return c, nil
	}
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		return nil, aperr.Wrap(err, "DAEMON_DIR_FAILED", fmt.Sprintf("failed to create %s: %v", homeDir, err), "check permissions")
	}

	lockPath := filepath.Join(homeDir, "daemon.lock")
	lockDeadline := time.Now().Add(10 * time.Second)
	var lockFile *os.File
	for {
		if c, _, err := Connect(homeDir); err == nil {
			return c, nil
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			lockFile = f
			break
		}
		if fi, serr := os.Stat(lockPath); serr == nil && time.Since(fi.ModTime()) > 15*time.Second {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(lockDeadline) {
			return nil, aperr.New("DAEMON_LOCK_TIMEOUT", "timed out waiting for concurrent daemon startup lock", "arboveil daemon status --json")
		}
		time.Sleep(30 * time.Millisecond)
	}
	defer func() {
		if lockFile != nil {
			_ = lockFile.Close()
		}
		_ = os.Remove(lockPath)
	}()

	// Re-check after acquiring lock in case the prior holder just finished booting the daemon.
	if c, _, err := Connect(homeDir); err == nil {
		return c, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, aperr.Wrap(err, "DAEMON_SPAWN_FAILED", "cannot locate arboveil executable", "arboveil daemon --foreground")
	}
	if proxyPort <= 0 {
		proxyPort = config.DefaultProxyPort
	}
	if err := startDetachedDaemon(exe, homeDir, proxyPort); err != nil {
		return nil, aperr.Wrap(err, "DAEMON_SPAWN_FAILED", fmt.Sprintf("failed to launch background daemon: %v", err), "arboveil daemon --foreground")
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if c, _, err := Connect(homeDir); err == nil {
			return c, nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	return nil, aperr.New("DAEMON_START_TIMEOUT",
		fmt.Sprintf("arboveil daemon did not become healthy within 8s (proxy port %d)", proxyPort),
		fmt.Sprintf("arboveil daemon --foreground --proxy-port %d", proxyPort))
}

func daemonArgs(homeDir string, proxyPort int) []string {
	return []string{
		"daemon",
		"--foreground",
		"--home", homeDir,
		"--proxy-port", strconv.Itoa(proxyPort),
	}
}

// Meta returns the connected daemon metadata.
func (c *Client) Meta() Meta {
	return c.meta
}

// Health queries /health on the daemon.
func (c *Client) Health() (*HealthInfo, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+c.meta.ControlAddr+"/health", nil)
	if err != nil {
		return nil, err
	}
	short := &http.Client{Timeout: 2 * time.Second}
	resp, err := short.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daemon health returned %d", resp.StatusCode)
	}
	var h HealthInfo
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return nil, err
	}
	return &h, nil
}

const defaultRPCTimeout = 15 * time.Second

func (c *Client) doJSON(ctx context.Context, method, path string, payload any, out any) error {
	// Cleanup can include a database drop or removal of a large dependency tree.
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		t := c.rpcTimeout
		if t <= 0 {
			t = defaultRPCTimeout
			if cleanupRPC(path) {
				t = cleanupTimeout
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}
	// An older daemon ignores newer isolation settings and still reports success.
	switch path {
	case "/hydrate", "/hydrate/env", "/worktree/clean", "/db/reset", "/db/gc", "/redis/flush":
		if c.meta.Protocol < isolationProtocol {
			return aperr.New("DAEMON_OUTDATED", "the running daemon is from an older arboveil and would skip this version's database and Redis isolation", "arboveil daemon stop --json, then run the command again")
		}
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.meta.ControlAddr+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.meta.Token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_RPC_FAILED", fmt.Sprintf("daemon request %s failed: %v", path, err), "arboveil doctor --json")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errEnv struct {
			Code       string         `json:"code"`
			Reason     string         `json:"reason"`
			FixCommand string         `json:"fix_command"`
			Details    map[string]any `json:"details"`
		}
		if json.Unmarshal(raw, &errEnv) == nil && errEnv.Code != "" {
			return (&aperr.Error{
				Code:       errEnv.Code,
				Reason:     errEnv.Reason,
				FixCommand: errEnv.FixCommand,
				Details:    errEnv.Details,
			})
		}
		return aperr.New("DAEMON_ERROR", fmt.Sprintf("daemon returned HTTP %d: %s", resp.StatusCode, string(raw)), "arboveil doctor --json")
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// Down stops all running services for a worktree.
func (c *Client) Down(ctx context.Context, worktreePath string) error {
	return c.doJSON(ctx, http.MethodPost, "/worktree/down", worktreeOnlyReq{WorktreePath: worktreePath}, nil)
}

type CleanResult struct {
	DBName     string
	Unlinked   []string
	RedisFlush string // empty when the worktree held no Redis lease
}

func Clean(ctx context.Context, home string, port int, path string) (CleanResult, error) {
	var out CleanResult
	err := request(ctx, home, port, "/worktree/clean", worktreeOnlyReq{WorktreePath: path}, &out)
	return out, err
}

// query asks one of the daemon's filtered reads, leaving it time to wait.
func (c *Client) query(ctx context.Context, path string, q url.Values, f Filter, out any) error {
	f.encode(q)
	if (f.narrows() || f.Wait > 0) && c.meta.Protocol < queryProtocol {
		return aperr.New("DAEMON_OUTDATED", "the running daemon is from an older arboveil and would ignore these filters", "arboveil daemon stop --json, then run the command again")
	}
	if f.Wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, min(f.Wait, MaxWait)+defaultRPCTimeout)
		defer cancel()
	}
	return c.doJSON(ctx, http.MethodGet, path+"?"+q.Encode(), nil, out)
}

// Logs fetches the tail of a worktree's service logs; timedOut reports that a
// wait ended with no match.
func (c *Client) Logs(ctx context.Context, worktreePath, service string, tail int, stderrOnly bool, f Filter) (lines []supervisor.LogLine, timedOut bool, _ error) {
	q := url.Values{}
	q.Set("worktree", worktreePath)
	if service != "" {
		q.Set("service", service)
	}
	if tail > 0 {
		q.Set("tail", strconv.Itoa(tail))
	}
	if stderrOnly {
		q.Set("stderr", "true")
	}
	var resp struct {
		Lines    []supervisor.LogLine `json:"lines"`
		TimedOut bool                 `json:"timed_out"`
	}
	err := c.query(ctx, "/worktree/logs", q, f, &resp)
	return resp.Lines, resp.TimedOut, err
}

// Trace fetches Flight Recorder entries for a worktree.
func (c *Client) Trace(ctx context.Context, worktreePath string, errorsOnly bool, limit int, f Filter) (entries []proxy.TraceEntry, timedOut bool, _ error) {
	q := url.Values{}
	q.Set("worktree", worktreePath)
	if errorsOnly {
		q.Set("errors", "true")
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if f.Service != "" {
		q.Set("service", f.Service)
	}
	var resp struct {
		Traces   []proxy.TraceEntry `json:"traces"`
		TimedOut bool               `json:"timed_out"`
	}
	err := c.query(ctx, "/worktree/trace", q, f, &resp)
	return resp.Traces, resp.TimedOut, err
}

// Inbox fetches captured SMTP emails and HTTP webhooks for a worktree.
func (c *Client) Inbox(ctx context.Context, worktreePath string, f Filter) (smtpPort int, msgs []sink.Message, timedOut bool, _ error) {
	q := url.Values{}
	q.Set("worktree", worktreePath)
	var resp struct {
		SMTPPort int            `json:"smtp_port"`
		Messages []sink.Message `json:"messages"`
		TimedOut bool           `json:"timed_out"`
	}
	err := c.query(ctx, "/worktree/inbox", q, f, &resp)
	return resp.SMTPPort, resp.Messages, resp.TimedOut, err
}

// ClearInbox clears captured inbox messages for a worktree.
func (c *Client) ClearInbox(ctx context.Context, worktreePath string) error {
	return c.doJSON(ctx, http.MethodPost, "/worktree/inbox/clear", worktreeOnlyReq{WorktreePath: worktreePath}, nil)
}

// Services returns live service statuses for a worktree.
func (c *Client) Services(ctx context.Context, worktreePath string) ([]supervisor.ServiceStatus, error) {
	q := url.Values{}
	q.Set("worktree", worktreePath)
	var resp struct {
		OK       bool                       `json:"ok"`
		Services []supervisor.ServiceStatus `json:"services"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/worktree/services?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	return resp.Services, nil
}

// GC triggers immediate orphan worktree reconciliation in the daemon.
func (c *Client) GC(ctx context.Context) ([]ReapedWorktree, error) {
	var resp struct {
		OK     bool             `json:"ok"`
		Reaped []ReapedWorktree `json:"reaped"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/gc", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Reaped, nil
}

// A shutdown acknowledgement precedes teardown. Wait for ownership release before the caller can restart or replace the binary.
func (c *Client) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return waitShutdown(ctx, c.meta, c.homeDir, func() error { return c.doJSON(ctx, http.MethodPost, "/shutdown", nil, nil) })
}

// A daemon that stops a held command's tree takes the hold on guardPath. An
// older one only has holdPath, which keeps it awake and reads nothing.
const (
	holdPath  = "/exec/hold"
	guardPath = "/exec/guard"
)

const holdDone = "done"

// ExecHold is an authenticated request open for as long as a command runs. It
// keeps the daemon awake, and the daemon stops the command's tree if the
// connection drops without Release.
type ExecHold struct {
	cancel context.CancelFunc
	out    *io.PipeWriter
	in     *bufio.Reader
	body   io.ReadCloser
	guards bool
}

// HoldExec opens the hold, which also keeps leases to their worktree until it ends.
func HoldExec(ctx context.Context, home string, leases ...ExecLease) (*ExecHold, error) {
	return HoldExecIn(ctx, home, "", ExecMail{}, leases...)
}

// ExecMail is the sink a command's environment names; the zero value is none.
type ExecMail struct {
	Worktree string
	Port     int
}

const mailPortTaken = "the worktree's mail port was taken"

// HoldExecIn also keeps that sink listening while the command runs, and awake,
// if not empty, is the worktree whose preview does not sleep meanwhile.
func HoldExecIn(ctx context.Context, home, awake string, mail ExecMail, leases ...ExecLease) (*ExecHold, error) {
	meta, e := ReadMeta(home)
	if e != nil {
		return nil, e
	}
	query, wait := url.Values{}, defaultRPCTimeout
	for _, l := range leases {
		query = url.Values{"worktree": {l.Worktree}, "branch": {l.Branch}, "endpoint": {l.Endpoint}, "db": {strconv.Itoa(l.DB)}}
		// The answer waits for a hydrate of the same worktree, which may migrate.
		wait = 10 * time.Minute
	}
	if mail != (ExecMail{}) {
		query.Set("mail", mail.Worktree)
		query.Set("mail_port", strconv.Itoa(mail.Port))
		wait = 10 * time.Minute
	}
	if awake != "" {
		query.Set("awake", awake)
		// The answer waits for a start or sleep of the same worktree.
		wait = 10 * time.Minute
	}
	ctx, cancel := context.WithCancel(ctx)
	h := &ExecHold{cancel: cancel, guards: true}
	// The transport's header timeout starts only after the body, which stays open.
	late := time.AfterFunc(wait, cancel)
	defer late.Stop()
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	open := func(method, path string, body io.Reader) (*http.Response, error) {
		req, e := http.NewRequestWithContext(ctx, method, "http://"+meta.ControlAddr+path+"?"+query.Encode(), body)
		if e != nil {
			return nil, e
		}
		req.Header.Set("Authorization", "Bearer "+meta.Token)
		return client.Do(req)
	}
	read, write := io.Pipe()
	h.out = write
	resp, e := open(http.MethodPost, guardPath, read)
	if e == nil && resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		h.guards = false
		resp, e = open(http.MethodGet, holdPath, nil)
	}
	if e != nil {
		cancel()
		return nil, e
	}
	if resp.StatusCode == http.StatusConflict {
		why, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		resp.Body.Close()
		cancel()
		if strings.TrimSpace(string(why)) == mailPortTaken {
			return nil, aperr.New("LEASE_CHANGED", mailPortTaken+" before the command could start", "run the command again")
		}
		return nil, aperr.New("LEASE_CHANGED", "the worktree's Redis lease changed before the command could start", "run the command again")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("daemon exec lease: %s", resp.Status)
	}
	h.body, h.in = resp.Body, bufio.NewReader(resp.Body)
	return h, nil
}

// Guard returns once the daemon has taken on stopping a command not yet
// started. The update naming its process is not waited for: the command runs by
// then, and its timeout and signals are taken up only when Guard returns.
func (h *ExecHold) Guard(o supervisor.Owned) error {
	if !h.guards {
		return aperr.New("DAEMON_OUTDATED", "the running daemon cannot stop this command's processes if arboveil is killed", "arboveil daemon stop")
	}
	late := time.AfterFunc(defaultRPCTimeout, h.cancel)
	defer late.Stop()
	if e := json.NewEncoder(h.out).Encode(o); e != nil || o.PID != 0 {
		return e
	}
	_, e := h.in.ReadString('\n')
	return e
}

// Release tells the daemon the command is over, leaving alone what still runs.
func (h *ExecHold) Release() {
	late := time.AfterFunc(defaultRPCTimeout, h.cancel)
	defer late.Stop()
	if h.guards {
		if _, e := io.WriteString(h.out, holdDone+"\n"); e == nil {
			_ = h.out.Close()
			// The daemon ends its answer once it has read the release.
			_, _ = io.Copy(io.Discard, h.in)
		}
	}
	h.Close()
}

// Close drops the connection, as dying would.
func (h *ExecHold) Close() {
	h.cancel()
	_ = h.out.Close()
	_ = h.body.Close()
}
