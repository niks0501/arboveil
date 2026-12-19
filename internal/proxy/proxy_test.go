package proxy

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/smtp"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/sink"
)

type stubStderr struct {
	lines []string
}

func (s stubStderr) StderrWindow(worktreeKey, service string, from, to time.Time) []string {
	return append([]string(nil), s.lines...)
}

// Verifies *.localhost origin routing, RFC 6265 cookie isolation, Flight Recorder 5xx + stderr correlation, WebSocket HMR upgrades, and SMTP/webhook inbox capture.
func TestProxyOriginsCookiesFlightRecorderWebSocketAndInbox(t *testing.T) {
	masker := redact.NewMasker()
	masker.Add("sk_live_secret_token_987654")

	// Upstream A (returns 200, sets cookie, returns 500 on /boom)
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "alpha-session", Path: "/"})
			_, _ = w.Write([]byte("set-alpha"))
		case "/who":
			c, err := r.Cookie("sid")
			if err != nil {
				_, _ = w.Write([]byte("none"))
				return
			}
			_, _ = w.Write([]byte(c.Value))
		case "/boom":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("fatal error using sk_live_secret_token_987654"))
		default:
			_, _ = w.Write([]byte("alpha-ok"))
		}
	}))
	defer upA.Close()

	// Upstream B (separate worktree)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "beta-session", Path: "/"})
			_, _ = w.Write([]byte("set-beta"))
		case "/who":
			c, err := r.Cookie("sid")
			if err != nil {
				_, _ = w.Write([]byte("none"))
				return
			}
			_, _ = w.Write([]byte(c.Value))
		default:
			_, _ = w.Write([]byte("beta-ok"))
		}
	}))
	defer upB.Close()

	// Upstream HMR WebSocket server
	hmrLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hmrLn.Close()
	hmrPort := hmrLn.Addr().(*net.TCPAddr).Port
	go serveRawWS(hmrLn)

	sinkMgr := sink.NewManager(masker)
	defer sinkMgr.Close()

	stderrProv := stubStderr{lines: []string{"panic: nil checkout pointer at handler.go:42"}}
	srv := New(0, sinkMgr, stderrProv, masker)
	port, err := srv.Start()
	if err != nil {
		t.Fatalf("proxy Start failed: %v", err)
	}
	defer srv.Shutdown(context.Background())

	portA := mustPort(t, upA.URL)
	portB := mustPort(t, upB.URL)

	srv.RegisterWorktree("/wt/alpha", "demo", "wt-alpha")
	srv.SetServiceRoute("/wt/alpha", "demo", "wt-alpha", "api", portA, "/", false)
	srv.SetServiceRoute("/wt/alpha", "demo", "wt-alpha", "vite", hmrPort, "", true)
	smtpPort, err := sinkMgr.EnsureSMTP("/wt/alpha")
	if err != nil {
		t.Fatal(err)
	}

	srv.RegisterWorktree("/wt/beta", "demo", "wt-beta")
	srv.SetServiceRoute("/wt/beta", "demo", "wt-beta", "api", portB, "/", false)

	// 1. Verify RFC 6265 cookie isolation using a single shared cookie jar across both *.localhost origins.
	// Resolve *.localhost to 127.0.0.1 per RFC 6761 so hosts whose OS DNS lacks wildcard .localhost support still dial the proxy with the full Host header and origin cookie scope.
	jar, _ := cookiejar.New(nil)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if host, p, err := net.SplitHostPort(addr); err == nil {
					if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
						addr = net.JoinHostPort("127.0.0.1", p)
					}
				}
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}

	mustGet(t, client, fmt.Sprintf("http://wt-alpha.demo.localhost:%d/set", port))
	mustGet(t, client, fmt.Sprintf("http://wt-beta.demo.localhost:%d/set", port))

	gotA := mustGet(t, client, fmt.Sprintf("http://wt-alpha.demo.localhost:%d/who", port))
	gotB := mustGet(t, client, fmt.Sprintf("http://wt-beta.demo.localhost:%d/who", port))
	if gotA != "alpha-session" || gotB != "beta-session" {
		t.Fatalf("cookie isolation broken: alpha=%q beta=%q", gotA, gotB)
	}

	// 2. Verify Proxy Flight Recorder captures HTTP 500 with scrubbed response snippet and correlated stderr, while filtering out 200s.
	resp, err := client.Get(fmt.Sprintf("http://wt-alpha.demo.localhost:%d/boom", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 500 {
		t.Fatalf("expected 500 from /boom, got %d", resp.StatusCode)
	}

	var errTraces []TraceEntry
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		errTraces = srv.Traces("/wt/alpha", true, 10)
		if len(errTraces) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(errTraces) != 1 {
		t.Fatalf("expected exactly 1 error trace, got %d", len(errTraces))
	}
	tr := errTraces[0]
	if tr.Status != 500 || tr.Path != "/boom" {
		t.Fatalf("unexpected trace entry: %+v", tr)
	}
	if strings.Contains(tr.ResponseSnippet, "sk_live_secret_token_987654") {
		t.Fatalf("secret leaked in trace snippet: %q", tr.ResponseSnippet)
	}
	if !strings.Contains(tr.ResponseSnippet, "[REDACTED]") {
		t.Fatalf("expected scrubbed snippet, got %q", tr.ResponseSnippet)
	}
	if len(tr.StderrLines) == 0 || !strings.Contains(tr.StderrLines[0], "nil checkout pointer") {
		t.Fatalf("expected correlated stderr lines, got %+v", tr.StderrLines)
	}

	// 3. Verify WebSocket HMR upgrade forwarding through *.localhost proxy.
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: wt-alpha.demo.localhost:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", port)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 WebSocket upgrade through proxy, got %q (err=%v)", statusLine, err)
	}

	// 4. Verify embedded local SMTP sink + HTTP webhook catcher + inbox HTML UI.
	if err := smtp.SendMail(
		fmt.Sprintf("127.0.0.1:%d", smtpPort),
		nil,
		"app@demo.localhost",
		[]string{"user@example.test"},
		[]byte("Subject: Verify Reset\r\n\r\nClick https://wt-alpha.demo.localhost/reset"),
	); err != nil {
		t.Fatalf("SMTP send to local sink failed: %v", err)
	}

	whReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://inbox.wt-alpha.demo.localhost:%d/webhook/stripe", port), strings.NewReader(`{"event":"paid"}`))
	whReq.Header.Set("Authorization", "Bearer top-secret-header")
	whResp, err := client.Do(whReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = whResp.Body.Close()
	if whResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 from webhook catcher, got %d", whResp.StatusCode)
	}

	// Verify loopback 127.0.0.1 webhook route works with plain http.DefaultClient (no *.localhost DNS required).
	loopURL := LoopbackWebhookURL(port, "demo", "wt-alpha") + "/github"
	loopReq, _ := http.NewRequest(http.MethodPost, loopURL, strings.NewReader(`{"event":"push"}`))
	loopReq.Header.Set("X-Api-Key", "secret-webhook-key")
	loopResp, err := http.DefaultClient.Do(loopReq)
	if err != nil {
		t.Fatalf("loopback webhook POST failed: %v", err)
	}
	_ = loopResp.Body.Close()
	if loopResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 from loopback webhook catcher, got %d", loopResp.StatusCode)
	}

	// Verify unregistered worktree on loopback inbox route returns 404.
	missingResp, err := http.DefaultClient.Post(LoopbackWebhookURL(port, "demo", "unknown-wt"), "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("loopback missing worktree POST failed: %v", err)
	}
	_ = missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown worktree loopback webhook, got %d", missingResp.StatusCode)
	}

	msgs := sinkMgr.ReadMessages("/wt/alpha")
	if len(msgs) != 3 {
		t.Fatalf("expected 3 captured messages (email + host webhook + loopback webhook), got %d", len(msgs))
	}
	if msgs[0].Kind != "webhook" || msgs[0].Path != "/webhook/github" || msgs[0].Headers["X-Api-Key"] != "[REDACTED]" {
		t.Fatalf("expected loopback webhook with redacted header and /webhook/github path, got %+v", msgs[0])
	}
	if msgs[1].Kind != "webhook" || msgs[1].Headers["Authorization"] != "[REDACTED]" {
		t.Fatalf("expected redacted webhook header, got %+v", msgs[1])
	}
	if msgs[2].Kind != "email" || msgs[2].Subject != "Verify Reset" {
		t.Fatalf("expected captured SMTP email, got %+v", msgs[2])
	}

	uiHTML := mustGet(t, client, fmt.Sprintf("http://inbox.wt-alpha.demo.localhost:%d/", port))
	if !strings.Contains(uiHTML, "Verify Reset") || !strings.Contains(uiHTML, "/webhook/stripe") || !strings.Contains(uiHTML, "/webhook/github") {
		t.Fatalf("inbox HTML UI missing captured messages")
	}
	loopUIHTML := mustGet(t, http.DefaultClient, fmt.Sprintf("http://127.0.0.1:%d/_arboveil/inbox/demo/wt-alpha/", port))
	if !strings.Contains(loopUIHTML, "/webhook/github") {
		t.Fatalf("loopback inbox HTML UI missing captured webhook")
	}
}

func serveRawWS(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			br := bufio.NewReader(conn)
			var wsKey string
			for {
				line, err := br.ReadString('\n')
				if err != nil || strings.TrimSpace(line) == "" {
					break
				}
				if strings.HasPrefix(strings.ToLower(line), "sec-websocket-key:") {
					wsKey = strings.TrimSpace(line[len("sec-websocket-key:"):])
				}
			}
			h := sha1.Sum([]byte(wsKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			accept := base64.StdEncoding.EncodeToString(h[:])
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
			time.Sleep(100 * time.Millisecond)
		}(c)
	}
}

func mustPort(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	var p int
	_, _ = fmt.Sscanf(u.Port(), "%d", &p)
	return p
}

func mustGet(t *testing.T, client *http.Client, target string) string {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s failed: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// The preview must deliver event streams before their upstream finishes.
func TestProxyFlushesEventStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: preview ready\n\n")
		if e := http.NewResponseController(w).Flush(); e != nil {
			return
		}
		<-r.Context().Done()
	}))
	defer upstream.Close()
	proxy := New(0, nil, nil, nil)
	port, e := proxy.Start()
	if e != nil {
		t.Fatal(e)
	}
	defer proxy.Shutdown(context.Background())
	proxy.SetServiceRoute("checkout", "demo", "feature", "api", upstream.Listener.Addr().(*net.TCPAddr).Port, "/", false)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/events", port), nil)
	if e != nil {
		t.Fatal(e)
	}
	req.Host = "feature.demo.localhost"
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	if line, e := bufio.NewReader(resp.Body).ReadString('\n'); e != nil || line != "data: preview ready\n" {
		t.Fatalf("first event %q: %v", line, e)
	}
}

// Proxy recording must scrub captured request URLs at the recording boundary
// and on read while forwarding the original unmodified URL and query string upstream.
func TestProxyRecordsScrubbedRequestURLWithoutAlteringUpstream(t *testing.T) {
	masker := redact.NewMasker()
	masker.Add("known-env-token-42")
	masker.Add("known/path&secret")

	var receivedURIs []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedURIs = append(receivedURIs, r.URL.RequestURI())
		if strings.HasPrefix(r.URL.Path, "/boom") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("failed with known-env-token-42"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	srv := New(0, nil, nil, masker)
	port, err := srv.Start()
	if err != nil {
		t.Fatalf("proxy Start failed: %v", err)
	}
	defer srv.Shutdown(context.Background())

	srv.RegisterWorktree("/wt/secret", "demo", "wt-secret")
	srv.SetServiceRoute("/wt/secret", "demo", "wt-secret", "api", mustPort(t, upstream.URL), "/", false)

	requests := []struct {
		rawURI    string
		wantTrace string
		wantCode  int
	}{
		{
			rawURI:    "/ok?token=known-env-token-42&code=opaque-oauth-code-77&page=2",
			wantTrace: "/ok?token=[REDACTED]&code=[REDACTED]&page=[REDACTED]",
			wantCode:  http.StatusOK,
		},
		{
			rawURI:    "/boom/known%2Fpath%26secret?api_key=unregistered-key-99&bare_token_88",
			wantTrace: "/boom/[REDACTED]?api_key=[REDACTED]&[REDACTED]",
			wantCode:  http.StatusInternalServerError,
		},
		{
			rawURI:    "/boom/sk_live_path_secret_987654/late-secret-value?sig=hmac_sig_555",
			wantTrace: "/boom/[REDACTED]/late-secret-value?sig=[REDACTED]",
			wantCode:  http.StatusInternalServerError,
		},
	}

	client := &http.Client{Timeout: 5 * time.Second}
	for _, tc := range requests {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, tc.rawURI), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "wt-secret.demo.localhost"
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s failed: %v", tc.rawURI, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.wantCode {
			t.Fatalf("GET %s status = %d, want %d", tc.rawURI, resp.StatusCode, tc.wantCode)
		}
	}

	// Upstream must have received every exact unmodified URI and query value.
	if len(receivedURIs) != len(requests) {
		t.Fatalf("upstream received %d requests, want %d", len(receivedURIs), len(requests))
	}
	for i, tc := range requests {
		if receivedURIs[i] != tc.rawURI {
			t.Fatalf("upstream request %d altered: got %q, want %q", i, receivedURIs[i], tc.rawURI)
		}
	}

	// Verify the in-memory ring buffer itself holds only scrubbed paths (recording boundary).
	srv.mu.RLock()
	ring := srv.traces["/wt/secret"]
	srv.mu.RUnlock()
	ring.mu.Lock()
	stored := append([]TraceEntry(nil), ring.entries...)
	ring.mu.Unlock()
	if len(stored) != len(requests) {
		t.Fatalf("stored %d traces, want %d", len(stored), len(requests))
	}
	forbidden := []string{
		"known-env-token-42",
		"opaque-oauth-code-77",
		"known/path&secret",
		"known%2Fpath%26secret",
		"unregistered-key-99",
		"bare_token_88",
		"sk_live_path_secret_987654",
		"hmac_sig_555",
	}
	for i, tc := range requests {
		if stored[i].Path != tc.wantTrace {
			t.Fatalf("stored trace %d path = %q, want %q", i, stored[i].Path, tc.wantTrace)
		}
		for _, bad := range forbidden {
			if strings.Contains(stored[i].Path, bad) || strings.Contains(stored[i].ResponseSnippet, bad) {
				t.Fatalf("stored trace %d leaked %q: %+v", i, bad, stored[i])
			}
		}
	}

	// A secret registered after capture must still be scrubbed when reading Traces.
	masker.Add("late-secret-value")
	traces := srv.Traces("/wt/secret", false, 10)
	if len(traces) != len(requests) {
		t.Fatalf("Traces returned %d entries, want %d", len(traces), len(requests))
	}
	if traces[0].Path != "/boom/[REDACTED]/[REDACTED]?sig=[REDACTED]" {
		t.Fatalf("newest trace did not scrub late-registered secret: %q", traces[0].Path)
	}

	// Unmatched 502 error response must not echo a registered secret from the request path.
	srv.ClearServices("/wt/secret")
	missReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/missing/known-env-token-42?token=opaque", port), nil)
	if err != nil {
		t.Fatal(err)
	}
	missReq.Host = "wt-secret.demo.localhost"
	missResp, err := client.Do(missReq)
	if err != nil {
		t.Fatal(err)
	}
	missBody, _ := io.ReadAll(missResp.Body)
	_ = missResp.Body.Close()
	if missResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 when no service running, got %d", missResp.StatusCode)
	}
	if strings.Contains(string(missBody), "known-env-token-42") || strings.Contains(string(missBody), "opaque") {
		t.Fatalf("502 error leaked secret from request URL: %s", string(missBody))
	}
}
