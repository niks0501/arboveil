package sink

import (
	"bufio"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/notify"
	"github.com/niks0501/arboveil/internal/redact"
)

const maxMessagesPerWorktree = 200

// Message represents a captured outbound email or HTTP webhook for a worktree.
type Message struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"` // "email" | "webhook"
	Worktree  string            `json:"worktree"`
	Timestamp string            `json:"timestamp"`
	From      string            `json:"from,omitempty"`
	To        []string          `json:"to,omitempty"`
	Subject   string            `json:"subject,omitempty"`
	Method    string            `json:"method,omitempty"`
	Path      string            `json:"path,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      string            `json:"body"`
	SizeBytes int               `json:"size_bytes"`
}

type worktreeInbox struct {
	mu          sync.Mutex
	listener    net.Listener
	port        int
	messages    []Message
	seq         int64
	readThrough int64
}

// Manager hosts embedded local SMTP servers and HTTP webhook catchers scoped per worktree.
type Manager struct {
	BeginCapture func() func()
	mu           sync.Mutex
	inboxes      map[string]*worktreeInbox // worktreeKey -> inbox
	masker       *redact.Masker
	changed      notify.Hub
}

// NewManager creates a new side-effect sink manager.
func NewManager(masker *redact.Masker) *Manager {
	if masker == nil {
		masker = redact.NewMasker()
	}
	return &Manager{
		inboxes: make(map[string]*worktreeInbox),
		masker:  masker,
	}
}

// EnsureSMTP is BindSMTP with no preferred port.
func (m *Manager) EnsureSMTP(worktreeKey string) (int, error) { return m.BindSMTP(worktreeKey, 0) }

// BindSMTP ensures a worktree has a dedicated loopback SMTP listener, on
// preferred when that port is free, and returns its port.
func (m *Manager) BindSMTP(worktreeKey string, preferred int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ib, ok := m.inboxes[worktreeKey]; ok && ib.listener != nil {
		return ib.port, nil
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", preferred))
	if err != nil && preferred != 0 {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return 0, fmt.Errorf("failed to bind local SMTP sink: %w", err)
	}
	return m.serve(worktreeKey, ln), nil
}

// serve accepts mail for worktreeKey on ln. The caller holds m.mu.
func (m *Manager) serve(worktreeKey string, ln net.Listener) int {
	ib, ok := m.inboxes[worktreeKey]
	if !ok {
		ib = &worktreeInbox{}
		m.inboxes[worktreeKey] = ib
	}
	ib.listener = ln
	ib.port = ln.Addr().(*net.TCPAddr).Port

	go m.acceptSMTP(worktreeKey, ln)
	return ib.port
}

// UnbindSMTP closes worktreeKey's listener and keeps its captured messages.
func (m *Manager) UnbindSMTP(worktreeKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ib, ok := m.inboxes[worktreeKey]; ok && ib.listener != nil {
		_ = ib.listener.Close()
		ib.listener = nil
	}
}

// BindExact reports whether worktreeKey listens on port, binding it if nothing
// is listening for the worktree. It never moves to another port.
func (m *Manager) BindExact(worktreeKey string, port int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ib, ok := m.inboxes[worktreeKey]; ok && ib.listener != nil {
		return ib.port == port
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	m.serve(worktreeKey, ln)
	return true
}

// SMTPPort returns the port worktreeKey's listener is on, or 0 while none listens.
func (m *Manager) SMTPPort(worktreeKey string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ib, ok := m.inboxes[worktreeKey]; ok && ib.listener != nil {
		return ib.port
	}
	return 0
}

// RemoveWorktree closes the SMTP listener and drops captured messages for worktreeKey.
func (m *Manager) RemoveWorktree(worktreeKey string) {
	m.mu.Lock()
	ib, ok := m.inboxes[worktreeKey]
	delete(m.inboxes, worktreeKey)
	m.mu.Unlock()
	if ok && ib.listener != nil {
		_ = ib.listener.Close()
	}
}

// Close stops all active SMTP listeners.
func (m *Manager) Close() {
	m.mu.Lock()
	all := make([]*worktreeInbox, 0, len(m.inboxes))
	for k, ib := range m.inboxes {
		all = append(all, ib)
		delete(m.inboxes, k)
	}
	m.mu.Unlock()
	for _, ib := range all {
		if ib.listener != nil {
			_ = ib.listener.Close()
		}
	}
}

// Changed is closed when a message of the worktree is next captured.
func (m *Manager) Changed(worktreeKey string) <-chan struct{} {
	return m.changed.Changed(worktreeKey)
}

// ReadMessages marks the returned snapshot read without deleting it.
func (m *Manager) ReadMessages(worktreeKey string) []Message {
	msgs, through := m.Messages(worktreeKey)
	m.MarkRead(worktreeKey, through)
	return msgs
}

// MarkRead marks read what Messages returned up to through.
func (m *Manager) MarkRead(worktreeKey string, through int64) {
	m.mu.Lock()
	ib, ok := m.inboxes[worktreeKey]
	m.mu.Unlock()
	if !ok {
		return
	}
	ib.mu.Lock()
	defer ib.mu.Unlock()
	ib.readThrough = max(ib.readThrough, through)
}

// Messages returns the captured messages newest first, leaving them unread, with
// the mark that reading them would reach.
func (m *Manager) Messages(worktreeKey string) ([]Message, int64) {
	m.mu.Lock()
	ib, ok := m.inboxes[worktreeKey]
	m.mu.Unlock()
	if !ok {
		return []Message{}, 0
	}
	ib.mu.Lock()
	defer ib.mu.Unlock()
	out := make([]Message, len(ib.messages))
	for i := range ib.messages {
		msg := ib.messages[i]
		if msg.Path != "" {
			msg.Path = m.masker.ScrubRequestURIString(msg.Path)
		}
		out[len(ib.messages)-1-i] = msg
	}
	return out, ib.seq
}

// Clear removes all captured messages for worktreeKey while keeping its SMTP listener open.
func (m *Manager) Clear(worktreeKey string) {
	m.mu.Lock()
	ib, ok := m.inboxes[worktreeKey]
	m.mu.Unlock()
	if !ok {
		return
	}
	ib.mu.Lock()
	ib.messages = nil
	ib.readThrough = ib.seq
	ib.mu.Unlock()
}

func (m *Manager) HasUnread() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ib := range m.inboxes {
		ib.mu.Lock()
		unread := ib.unread() > 0
		ib.mu.Unlock()
		if unread {
			return true
		}
	}
	return false
}

func (m *Manager) appendMessage(worktreeKey string, msg Message) bool {
	if m.BeginCapture != nil {
		done := m.BeginCapture()
		if done == nil {
			return false
		}
		defer done()
	}
	m.mu.Lock()
	ib, ok := m.inboxes[worktreeKey]
	if !ok {
		ib = &worktreeInbox{}
		m.inboxes[worktreeKey] = ib
	}
	m.mu.Unlock()

	ib.mu.Lock()
	defer ib.mu.Unlock()
	ib.seq++
	msg.ID = fmt.Sprintf("msg-%d", ib.seq)
	msg.Worktree = worktreeKey
	if msg.Timestamp == "" {
		msg.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	msg.Body = m.masker.Scrub(msg.Body)
	msg.Subject = m.masker.Scrub(msg.Subject)
	if msg.Path != "" {
		msg.Path = m.masker.ScrubRequestURIString(msg.Path)
	}
	if len(ib.messages) >= maxMessagesPerWorktree {
		ib.messages = append(ib.messages[1:], msg)
	} else {
		ib.messages = append(ib.messages, msg)
	}
	m.changed.Notify(worktreeKey)
	return true
}

func (m *Manager) acceptSMTP(worktreeKey string, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go m.handleSMTPConn(worktreeKey, conn)
	}
}

func (m *Manager) handleSMTPConn(worktreeKey string, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))

	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	writeLine := func(s string) {
		_, _ = rw.WriteString(s + "\r\n")
		_ = rw.Flush()
	}

	writeLine("220 arboveil.localhost ESMTP Arboveil Side-Effect Sink")

	var from string
	var to []string
	var inData bool
	var dataLines []string

	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")

		if inData {
			if line == "." {
				rawBody := strings.Join(dataLines, "\n")
				headers, body := splitMailHeaders(rawBody)
				subject := headers["Subject"]
				accepted := m.appendMessage(worktreeKey, Message{
					Kind:      "email",
					From:      from,
					To:        append([]string(nil), to...),
					Subject:   subject,
					Headers:   scrubHeaders(headers, m.masker),
					Body:      body,
					SizeBytes: len(rawBody),
				})
				from = ""
				to = nil
				dataLines = nil
				inData = false
				if !accepted {
					writeLine("451 4.3.2 sink shutting down")
					return
				}
				writeLine("250 2.0.0 OK captured by arboveil sink")
				continue
			}
			// RFC 5321 dot-unstuffing
			if strings.HasPrefix(line, "..") {
				line = line[1:]
			}
			dataLines = append(dataLines, line)
			continue
		}

		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			writeLine("250-arboveil.localhost")
			writeLine("250-PIPELINING")
			writeLine("250-8BITMIME")
			writeLine("250-AUTH PLAIN LOGIN")
			writeLine("250 OK")
		case strings.HasPrefix(upper, "HELO"):
			writeLine("250 arboveil.localhost")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			// Without an initial response the client waits for this challenge (RFC 4954).
			if strings.TrimSpace(upper) == "AUTH PLAIN" {
				writeLine("334 ")
				response, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(response) == "*" {
					writeLine("501 5.7.0 Authentication cancelled")
					continue
				}
			}
			writeLine("235 2.7.0 Authentication accepted by local sink")
		case strings.HasPrefix(upper, "AUTH LOGIN"):
			writeLine("334 VXNlcm5hbWU6")
			_, _ = rw.ReadString('\n')
			writeLine("334 UGFzc3dvcmQ6")
			_, _ = rw.ReadString('\n')
			writeLine("235 2.7.0 Authentication accepted by local sink")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			from = cleanSMTPAddr(line[len("MAIL FROM:"):])
			writeLine("250 2.1.0 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			to = append(to, cleanSMTPAddr(line[len("RCPT TO:"):]))
			writeLine("250 2.1.5 OK")
		case upper == "DATA":
			inData = true
			dataLines = nil
			writeLine("354 Start mail input; end with <CRLF>.<CRLF>")
		case upper == "RSET":
			from = ""
			to = nil
			dataLines = nil
			writeLine("250 2.0.0 OK")
		case upper == "NOOP":
			writeLine("250 2.0.0 OK")
		case upper == "QUIT":
			writeLine("221 2.0.0 Bye")
			return
		default:
			writeLine("250 OK")
		}
	}
}

func cleanSMTPAddr(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, ' '); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return s
}

func splitMailHeaders(raw string) (map[string]string, string) {
	headers := make(map[string]string)
	parts := strings.SplitN(raw, "\n\n", 2)
	headerBlock := parts[0]
	body := ""
	if len(parts) == 2 {
		body = parts[1]
	}
	for _, line := range strings.Split(headerBlock, "\n") {
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			headers[k] = v
		}
	}
	if body == "" && len(headers) == 0 {
		body = raw
	}
	return headers, body
}

func scrubHeaders(in map[string]string, masker *redact.Masker) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		upper := strings.ToUpper(k)
		if upper == "AUTHORIZATION" || upper == "COOKIE" || upper == "X-API-KEY" || redact.IsSensitiveKey(k) {
			out[k] = "[REDACTED]"
		} else {
			out[k] = masker.Scrub(v)
		}
	}
	return out
}

// ServeHTTP serves the worktree's local inbox UI, JSON API, and webhook catcher at inbox.<wt>.<project>.localhost.
func (m *Manager) ServeHTTP(worktreeKey, displaySlug, project string, w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	// Webhook catcher endpoints: any POST/PUT/PATCH to /webhook*, /hook*, or /capture*
	if (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) &&
		(strings.HasPrefix(path, "/webhook") || strings.HasPrefix(path, "/hook") || strings.HasPrefix(path, "/capture")) {
		bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		hdrs := make(map[string]string, len(r.Header))
		for k, vals := range r.Header {
			hdrs[k] = strings.Join(vals, ", ")
		}
		accepted := m.appendMessage(worktreeKey, Message{
			Kind:      "webhook",
			Method:    r.Method,
			Path:      m.masker.ScrubRequestURI(r.URL),
			Headers:   scrubHeaders(hdrs, m.masker),
			Body:      string(bodyBytes),
			SizeBytes: len(bodyBytes),
		})
		w.Header().Set("Content-Type", "application/json")
		if !accepted {
			http.Error(w, "sink shutting down", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"captured": true,
			"worktree": displaySlug,
			"path":     m.masker.ScrubRequestURI(r.URL),
		})
		return
	}

	if path == "/api/messages" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"worktree":  displaySlug,
			"project":   project,
			"smtp_port": m.SMTPPort(worktreeKey),
			"messages":  m.ReadMessages(worktreeKey),
		})
		return
	}

	if path == "/api/clear" && r.Method == http.MethodPost {
		m.Clear(worktreeKey)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "cleared": true})
		return
	}

	// Render the clean local Inbox HTML UI
	msgs := m.ReadMessages(worktreeKey)
	emailCount := 0
	webhookCount := 0
	for _, msg := range msgs {
		if msg.Kind == "email" {
			emailCount++
		} else {
			webhookCount++
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = inboxTemplate.Execute(w, map[string]any{
		"Slug":         displaySlug,
		"Project":      project,
		"SMTPPort":     m.SMTPPort(worktreeKey),
		"Messages":     msgs,
		"EmailCount":   emailCount,
		"WebhookCount": webhookCount,
		"TotalCount":   len(msgs),
	})
}

var inboxTemplate = template.Must(template.New("inbox").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Arboveil Inbox — {{.Slug}}.{{.Project}}</title>
  <style>
    :root {
      --bg: #0f1419; --panel: #161d26; --panel-2: #1d2633; --line: #2a3647;
      --fg: #edf2f7; --muted: #94a3b8; --accent: #38bdf8; --ok: #34d399; --warn: #fbbf24;
    }
    @media (prefers-color-scheme: light) {
      :root {
        --bg: #f8fafc; --panel: #ffffff; --panel-2: #f1f5f9; --line: #cbd5e1;
        --fg: #0f172a; --muted: #475569; --accent: #0284c7; --ok: #059669; --warn: #d97706;
      }
    }
    * { box-sizing: border-box; }
    body { margin: 0; font-family: system-ui, -apple-system, Segoe UI, sans-serif; background: var(--bg); color: var(--fg); line-height: 1.5; }
    header { background: var(--panel); border-bottom: 1px solid var(--line); padding: 16px 24px; display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 12px; }
    .brand { font-weight: 700; font-size: 18px; letter-spacing: -0.01em; }
    .brand span { color: var(--accent); }
    .meta { display: flex; flex-wrap: wrap; gap: 10px; font-size: 13px; color: var(--muted); }
    .pill { background: var(--panel-2); border: 1px solid var(--line); border-radius: 999px; padding: 4px 10px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; color: var(--fg); }
    main { max-width: 960px; margin: 24px auto; padding: 0 20px 40px; }
    .stats { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin-bottom: 20px; }
    .stat { background: var(--panel); border: 1px solid var(--line); border-radius: 10px; padding: 14px 16px; }
    .stat-num { font-size: 26px; font-weight: 700; }
    .stat-label { font-size: 12px; color: var(--muted); text-transform: uppercase; letter-spacing: 0.04em; }
    .card { background: var(--panel); border: 1px solid var(--line); border-radius: 10px; padding: 16px; margin-bottom: 14px; }
    .card-head { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 8px; }
    .badge { display: inline-block; font-size: 11px; font-weight: 600; text-transform: uppercase; padding: 2px 8px; border-radius: 6px; font-family: ui-monospace, monospace; }
    .badge-email { background: rgba(56, 189, 248, 0.16); color: var(--accent); border: 1px solid var(--accent); }
    .badge-webhook { background: rgba(52, 211, 153, 0.16); color: var(--ok); border: 1px solid var(--ok); }
    .subject { font-weight: 600; font-size: 15px; }
    .time { font-size: 12px; color: var(--muted); font-family: ui-monospace, monospace; }
    .addrs { font-size: 13px; color: var(--muted); margin-bottom: 10px; }
    pre { margin: 0; background: var(--panel-2); border: 1px solid var(--line); border-radius: 8px; padding: 12px; overflow-x: auto; font-size: 12.5px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; white-space: pre-wrap; word-break: break-word; }
    .empty { text-align: center; padding: 48px 20px; background: var(--panel); border: 1px dashed var(--line); border-radius: 12px; color: var(--muted); }
  </style>
</head>
<body>
  <header>
    <div class="brand"><span>arboveil</span> side-effect inbox</div>
    <div class="meta">
      <span class="pill">{{.Slug}}.{{.Project}}</span>
      <span class="pill">{{if .SMTPPort}}SMTP 127.0.0.1:{{.SMTPPort}}{{else}}SMTP not listening{{end}}</span>
      <span class="pill">Webhook POST /webhook</span>
    </div>
  </header>
  <main>
    <div class="stats">
      <div class="stat"><div class="stat-num">{{.TotalCount}}</div><div class="stat-label">Captured Events</div></div>
      <div class="stat"><div class="stat-num">{{.EmailCount}}</div><div class="stat-label">SMTP Emails</div></div>
      <div class="stat"><div class="stat-num">{{.WebhookCount}}</div><div class="stat-label">HTTP Webhooks</div></div>
    </div>
    {{if .Messages}}
      {{range .Messages}}
      <article class="card">
        <div class="card-head">
          <div>
            {{if eq .Kind "email"}}
              <span class="badge badge-email">Email</span>
              <span class="subject">{{if .Subject}}{{.Subject}}{{else}}(no subject){{end}}</span>
            {{else}}
              <span class="badge badge-webhook">Webhook</span>
              <span class="subject">{{.Method}} {{.Path}}</span>
            {{end}}
          </div>
          <span class="time">{{.Timestamp}}</span>
        </div>
        {{if eq .Kind "email"}}
        <div class="addrs">From: <code>{{.From}}</code> &middot; To: <code>{{range $i, $t := .To}}{{if $i}}, {{end}}{{$t}}{{end}}</code></div>
        {{end}}
        <pre>{{.Body}}</pre>
      </article>
      {{end}}
    {{else}}
      <div class="empty">
        <p>No outbound emails or webhooks captured yet for <strong>{{.Slug}}</strong>.</p>
        <p>{{if .SMTPPort}}Send SMTP mail to <code>127.0.0.1:{{.SMTPPort}}</code> or POST{{else}}POST{{end}} to <code>/webhook</code>.</p>
      </div>
    {{end}}
  </main>
</body>
</html>
`))

func (ib *worktreeInbox) unread() int {
	return int(min(ib.seq-ib.readThrough, int64(len(ib.messages))))
}

func (m *Manager) Unread(key string) int {
	m.mu.Lock()
	ib := m.inboxes[key]
	m.mu.Unlock()
	if ib == nil {
		return 0
	}
	ib.mu.Lock()
	defer ib.mu.Unlock()
	return ib.unread()
}
