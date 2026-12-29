package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/notify"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/sink"
)

const (
	MaxTracesPerWorktree = 200
	maxSnippetBytes      = 4096
)

// StderrProvider fetches timestamped stderr lines from a running supervised service for 5xx correlation.
type StderrProvider interface {
	StderrWindow(worktreeKey, service string, from, to time.Time) []string
}

// ServiceTarget describes one upstream service route inside a worktree.
type ServiceTarget struct {
	Name     string
	Port     int
	Route    string
	HMR      bool
	HMRPaths []string
	Target   *url.URL
	handler  *httputil.ReverseProxy
}

// WorktreeRoutes holds all routing targets for a registered worktree.
type WorktreeRoutes struct {
	activity    Activity
	WorktreeKey string
	Project     string
	Slug        string
	Services    map[string]ServiceTarget
}

// TraceEntry is one captured HTTP request in the Proxy Flight Recorder.
type TraceEntry struct {
	ID              string   `json:"id"`
	Timestamp       string   `json:"timestamp"`
	Worktree        string   `json:"worktree"`
	Service         string   `json:"service"`
	Method          string   `json:"method"`
	Host            string   `json:"host"`
	Path            string   `json:"path"`
	Status          int      `json:"status"`
	LatencyMS       int64    `json:"latency_ms"`
	IsError         bool     `json:"is_error"`
	ResponseSnippet string   `json:"response_snippet,omitempty"`
	StderrLines     []string `json:"stderr_lines,omitempty"`
	// Origin and CORSErrorHint are set only on a cross-origin request the browser is likely to have been refused.
	Origin        string `json:"origin,omitempty"`
	CORSErrorHint string `json:"cors_error_hint,omitempty"`
}

type traceRing struct {
	mu      sync.Mutex
	entries []TraceEntry
	seq     int64
}

func (r *traceRing) add(e TraceEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	e.ID = fmt.Sprintf("tr-%d", r.seq)
	if len(r.entries) >= MaxTracesPerWorktree {
		r.entries = append(r.entries[1:], e)
	} else {
		r.entries = append(r.entries, e)
	}
}

func (r *traceRing) list(errorsOnly bool, limit int) []TraceEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []TraceEntry
	for i := len(r.entries) - 1; i >= 0; i-- {
		e := r.entries[i]
		if errorsOnly && !e.IsError {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Server is the embedded *.localhost reverse proxy and Proxy Flight Recorder.
type Server struct {
	transport  *http.Transport
	mu         sync.RWMutex
	port       int
	listeners  []net.Listener
	httpSrv    *http.Server
	byHostKey  map[string]*WorktreeRoutes // "<slug>.<project>" -> routes
	byWorktree map[string]*WorktreeRoutes // worktreeKey -> routes
	traces     map[string]*traceRing      // worktreeKey -> ring
	sinkMgr    *sink.Manager
	stderrProv StderrProvider
	masker     *redact.Masker
	changed    notify.Hub
	// fleetSource is set before serving and may be nil.
	fleetSource FleetSource
}

// New creates a new *.localhost reverse proxy bound to port (0 assigns an ephemeral port).
func New(port int, sinkMgr *sink.Manager, stderrProv StderrProvider, masker *redact.Masker) *Server {
	if masker == nil {
		masker = redact.NewMasker()
	}
	s := &Server{transport: &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second},
		port:       port,
		byHostKey:  make(map[string]*WorktreeRoutes),
		byWorktree: make(map[string]*WorktreeRoutes),
		traces:     make(map[string]*traceRing),
		sinkMgr:    sinkMgr,
		stderrProv: stderrProv,
		masker:     masker,
	}
	s.httpSrv = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 30 * time.Second,
	}
	return s
}

// Start binds IPv4 127.0.0.1:<port> and (best-effort) IPv6 [::1]:<port> so *.localhost works across both stacks.
func (s *Server) Start() (int, error) {
	ln4, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", s.port))
	if err != nil {
		return 0, fmt.Errorf("failed to listen on 127.0.0.1:%d: %w", s.port, err)
	}
	actualPort := ln4.Addr().(*net.TCPAddr).Port
	s.port = actualPort
	s.listeners = append(s.listeners, ln4)

	// Windows resolves *.localhost to both ::1 and 127.0.0.1; binding [::1] prevents connection-refused retries.
	if ln6, err6 := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", actualPort)); err6 == nil {
		s.listeners = append(s.listeners, ln6)
	}

	for _, ln := range s.listeners {
		go func(l net.Listener) {
			_ = s.httpSrv.Serve(l)
		}(ln)
	}
	return actualPort, nil
}

// Port returns the actual bound proxy port.
func (s *Server) Port() int {
	return s.port
}

// Shutdown stops all listeners gracefully.
func (s *Server) Shutdown(ctx context.Context) error {
	defer s.transport.CloseIdleConnections()
	return s.httpSrv.Shutdown(ctx)
}

// RegisterWorktree ensures a worktree host route exists (even before services start, so inbox.<wt>.<project>.localhost works).
func (s *Server) RegisterWorktree(worktreeKey, project, slug string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hostKey := strings.ToLower(slug + "." + project)
	wr, ok := s.byWorktree[worktreeKey]
	if !ok {
		wr = &WorktreeRoutes{
			WorktreeKey: worktreeKey,
			Project:     strings.ToLower(project),
			Slug:        strings.ToLower(slug),
			Services:    make(map[string]ServiceTarget),
		}
		s.byWorktree[worktreeKey] = wr
	}
	delete(s.byHostKey, wr.Slug+"."+wr.Project)
	wr.Project = strings.ToLower(project)
	wr.Slug = strings.ToLower(slug)
	s.byHostKey[hostKey] = wr
	if _, ok := s.traces[worktreeKey]; !ok {
		s.traces[worktreeKey] = &traceRing{}
	}
}

// Activity holds a preview awake until the HTTP response or upgraded stream closes.
type Activity interface {
	Acquire(context.Context) (func(), error)
	State() string
}

func (s *Server) SetActivity(key string, a Activity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wr := s.byWorktree[key]; wr != nil {
		wr.activity = a
	}
}

// SetServiceRoute registers or updates an upstream service port for a worktree.
func (s *Server) SetServiceRoute(worktreeKey, project, slug, svcName string, port int, route string, hmr bool, hmrPaths ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hostKey := strings.ToLower(slug + "." + project)
	wr, ok := s.byWorktree[worktreeKey]
	if !ok {
		wr = &WorktreeRoutes{
			WorktreeKey: worktreeKey,
			Project:     strings.ToLower(project),
			Slug:        strings.ToLower(slug),
			Services:    make(map[string]ServiceTarget),
		}
		s.byWorktree[worktreeKey] = wr
	}
	s.byHostKey[hostKey] = wr
	u, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	wr.Services[strings.ToLower(svcName)] = ServiceTarget{
		Name:     svcName,
		Port:     port,
		Route:    route,
		HMR:      hmr,
		HMRPaths: hmrPaths,
		Target:   u, handler: s.upstream(u, slug, svcName, port),
	}
	if _, ok := s.traces[worktreeKey]; !ok {
		s.traces[worktreeKey] = &traceRing{}
	}
}

// FreezeTraces saves deferred stderr correlations before the supervisor
// releases the process log rings, without removing sleeping routes.
func (s *Server) FreezeTraces(worktreeKey string) {
	entries := s.Traces(worktreeKey, true, 0)
	if len(entries) == 0 {
		return
	}
	byID := make(map[string][]string, len(entries))
	for _, e := range entries {
		byID[e.ID] = e.StderrLines
	}
	s.mu.RLock()
	ring := s.traces[worktreeKey]
	s.mu.RUnlock()
	if ring == nil {
		return
	}
	ring.mu.Lock()
	defer ring.mu.Unlock()
	for i, e := range ring.entries {
		if lines, ok := byID[e.ID]; ok {
			ring.entries[i].StderrLines = lines
		}
	}
}

// ClearServices removes live upstream service routes for a worktree (on `down`) while keeping inbox routing.
func (s *Server) ClearServices(worktreeKey string) {
	s.FreezeTraces(worktreeKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	if wr, ok := s.byWorktree[worktreeKey]; ok {
		wr.activity = nil
		wr.Services = make(map[string]ServiceTarget)
	}
}

// RemoveWorktree evicts all routes and traces for a deleted/cleaned worktree.
func (s *Server) RemoveWorktree(worktreeKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wr, ok := s.byWorktree[worktreeKey]; ok {
		delete(s.byHostKey, strings.ToLower(wr.Slug+"."+wr.Project))
		delete(s.byWorktree, worktreeKey)
	}
	delete(s.traces, worktreeKey)
}

// Changed is closed when a request of the worktree is next recorded.
func (s *Server) Changed(worktreeKey string) <-chan struct{} {
	return s.changed.Changed(worktreeKey)
}

// Traces returns recorded flight-recorder entries for a worktree (newest first).
func (s *Server) Traces(worktreeKey string, errorsOnly bool, limit int) []TraceEntry {
	s.mu.RLock()
	ring, ok := s.traces[worktreeKey]
	s.mu.RUnlock()
	if !ok {
		return []TraceEntry{}
	}
	res := ring.list(errorsOnly, limit)
	if res == nil {
		return []TraceEntry{}
	}
	// Re-scrub on read to cover secrets registered after capture, and correlate
	// stderr on demand rather than delaying responses for the stderr pipe.
	for i, e := range res {
		res[i].Path = s.masker.ScrubRequestURIString(e.Path)
		res[i].Origin = s.masker.Scrub(e.Origin)
		if e.ResponseSnippet != "" {
			res[i].ResponseSnippet = s.masker.Scrub(e.ResponseSnippet)
		}
		if len(e.StderrLines) > 0 {
			lines := make([]string, len(e.StderrLines))
			for j, line := range e.StderrLines {
				lines[j] = s.masker.Scrub(line)
			}
			res[i].StderrLines = lines
			continue
		}
		if s.stderrProv == nil || !e.IsError {
			continue
		}
		start, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
		for _, line := range s.stderrProv.StderrWindow(worktreeKey, e.Service, start.Add(-250*time.Millisecond), start.Add(time.Duration(e.LatencyMS)*time.Millisecond+300*time.Millisecond)) {
			res[i].StderrLines = append(res[i].StderrLines, s.masker.Scrub(line))
		}
	}
	return res
}

// ActiveWorktreeCount returns the number of worktrees with at least one active service route.
func (s *Server) ActiveWorktreeCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, wr := range s.byWorktree {
		if len(wr.Services) > 0 {
			n++
		}
	}
	return n
}

// LoopbackWebhookURL returns a name-resolution-free 127.0.0.1 webhook catcher URL
// routed through the proxy for a worktree, usable by unmodified HTTP clients on any OS.
func LoopbackWebhookURL(proxyPort int, project, slug string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/_arboveil/inbox/%s/%s/webhook",
		proxyPort, strings.ToLower(project), strings.ToLower(slug))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := stripPort(r.Host)
	lowerHost := strings.ToLower(host)

	if !strings.HasSuffix(lowerHost, ".localhost") {
		if lowerHost == "localhost" || lowerHost == "127.0.0.1" || lowerHost == "::1" {
			if strings.HasPrefix(r.URL.Path, "/_arboveil/inbox/") {
				s.serveLoopbackInbox(w, r)
				return
			}
			s.serveIndex(w, r)
			return
		}
		writeProxyError(w, r, http.StatusNotFound, "UNKNOWN_HOST", fmt.Sprintf("host %q is not a *.localhost arboveil route", host))
		return
	}

	trimmed := strings.TrimSuffix(lowerHost, ".localhost")
	labels := strings.Split(trimmed, ".")
	if len(labels) < 2 {
		writeProxyError(w, r, http.StatusNotFound, "INVALID_ROUTE_HOST", fmt.Sprintf("expected <worktree>.<project>.localhost, got %q", host))
		return
	}

	// Host patterns:
	//   <slug>.<project>.localhost
	//   <service>.<slug>.<project>.localhost
	//   inbox.<slug>.<project>.localhost
	project := labels[len(labels)-1]
	slug := labels[len(labels)-2]
	sub := ""
	if len(labels) >= 3 {
		sub = strings.Join(labels[:len(labels)-2], ".")
	}
	hostKey := slug + "." + project

	s.mu.RLock()
	wr, ok := s.byHostKey[hostKey]
	var (
		activity Activity
		wtKey    string
		wtSlug   string
		wtProj   string
		ring     *traceRing
		target   ServiceTarget
		foundSvc bool
	)
	if ok && wr != nil {
		activity = wr.activity
		wtKey = wr.WorktreeKey
		wtSlug = wr.Slug
		wtProj = wr.Project
		ring = s.traces[wtKey]
		if sub != "inbox" {
			target, foundSvc = selectTarget(wr, sub, r)
		}
	}
	s.mu.RUnlock()

	if !ok || wr == nil {
		writeProxyError(w, r, http.StatusNotFound, "WORKTREE_NOT_REGISTERED", fmt.Sprintf("no active worktree registered for %s.localhost", hostKey))
		return
	}

	if sub == "inbox" {
		if s.sinkMgr != nil {
			s.sinkMgr.ServeHTTP(wtKey, wtSlug, wtProj, w, r)
			return
		}
		writeProxyError(w, r, http.StatusServiceUnavailable, "INBOX_DISABLED", "side-effect inbox sink is not enabled")
		return
	}

	if foundSvc && activity != nil {
		release, err := activity.Acquire(r.Context())
		if err != nil {
			writeProxyError(w, r, 503, "WAKE_FAILED", "preview could not start; check arboveil logs and retry")
			return
		}
		defer release()
		// Wake may replace every upstream port. Never dispatch to a retired route.
		s.mu.RLock()
		foundSvc = false
		if s.byHostKey[hostKey] == wr && wr.activity == activity {
			target, foundSvc = selectTarget(wr, sub, r)
		}
		s.mu.RUnlock()
	}
	if !foundSvc {
		safePath := s.masker.ScrubRequestURI(&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath})
		writeProxyError(w, r, http.StatusBadGateway, "SERVICE_NOT_RUNNING",
			fmt.Sprintf("no running service matched %s%s (run `arboveil up --json`)", host, safePath))
		return
	}

	start := time.Now()
	crw := &captureResponseWriter{
		ResponseWriter: w,
		status:         http.StatusOK,
	}

	target.handler.ServeHTTP(crw, r)
	end := time.Now()

	status := crw.status
	isErr := status >= 400
	snippet := ""
	if isErr {
		snippet = s.masker.Scrub(strings.TrimSpace(crw.buf.String()))
	}
	if ring != nil {
		origin, hint := s.corsHint(r, status, crw.Header())
		ring.add(TraceEntry{
			Timestamp:       start.UTC().Format(time.RFC3339Nano),
			Worktree:        wtSlug,
			Service:         target.Name,
			Method:          r.Method,
			Host:            r.Host,
			Path:            s.masker.ScrubRequestURI(r.URL),
			Status:          status,
			LatencyMS:       end.Sub(start).Milliseconds(),
			IsError:         isErr,
			ResponseSnippet: snippet,
			Origin:          origin,
			CORSErrorHint:   hint,
		})
		s.changed.Notify(wtKey)
	}
}

func (s *Server) upstream(u *url.URL, wtSlug, svcName string, port int) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: s.transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.Out.Host = pr.In.Host
			// ReverseProxy has already dropped the client's own X-Forwarded-For, -Host and -Proto.
			pr.SetXForwarded()
			// The port in the URL the client used, which a front forwarder may make differ from ours.
			_, fwdPort, err := net.SplitHostPort(pr.In.Host)
			if err != nil || fwdPort == "" {
				fwdPort = "80"
			}
			pr.Out.Header.Set("X-Forwarded-Port", fwdPort)
			pr.Out.Header.Set("X-Arboveil-Worktree", wtSlug)
		},
		// ReverseProxy flushes streaming and unknown-length responses immediately.
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			writeProxyError(rw, req, http.StatusBadGateway, "UPSTREAM_UNREACHABLE",
				fmt.Sprintf("service %q on 127.0.0.1:%d failed: %v", svcName, port, err))
		},
	}

}

// frameworkHMRPaths are the hot-reload endpoints of Next.js, webpack-dev-server and Phoenix LiveView.
var frameworkHMRPaths = []string{
	"/_next/webpack-hmr",
	"/_next/hmr",
	"/sockjs-node",
	"/live/websocket",
	"/phoenix/live_reload/socket",
}

// underPath reports whether path is prefix or lies below it, by whole segments.
func underPath(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func selectTarget(wr *WorktreeRoutes, sub string, r *http.Request) (ServiceTarget, bool) {
	if sub != "" {
		t, ok := wr.Services[strings.ToLower(sub)]
		return t, ok
	}
	if len(wr.Services) == 0 {
		return ServiceTarget{}, false
	}

	names := make([]string, 0, len(wr.Services))
	for k := range wr.Services {
		names = append(names, k)
	}
	sort.Strings(names)

	// A configured hmr_paths prefix is the user's own answer, so it beats every
	// guess below. The longest wins, then the alphabetically first service.
	var claimed ServiceTarget
	claimedLen := 0
	for _, name := range names {
		for _, p := range wr.Services[name].HMRPaths {
			if p = strings.TrimRight(p, "/"); len(p) > claimedLen && underPath(r.URL.Path, p) {
				claimed, claimedLen = wr.Services[name], len(p)
			}
		}
	}
	if claimedLen > 0 {
		return claimed, true
	}

	// Route WebSocket upgrades, Vite asset paths and known framework HMR paths to an HMR-enabled service.
	isWS := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	isHMRPath := strings.HasPrefix(r.URL.Path, "/@vite") ||
		strings.HasPrefix(r.URL.Path, "/__vite") ||
		strings.HasPrefix(r.URL.Path, "/@fs/") ||
		strings.HasPrefix(r.URL.Path, "/@react-refresh") ||
		slices.ContainsFunc(frameworkHMRPaths, func(p string) bool { return underPath(r.URL.Path, p) })

	if isWS || isHMRPath {
		// Sorted so several HMR services resolve to the alphabetically first one,
		// matching the supervisor's public/hot writer. Explicit subdomains bypass this.
		for _, name := range names {
			if t := wr.Services[name]; t.HMR {
				return t, true
			}
		}
	}

	// Longest path-prefix match among services declaring `route`.
	var best ServiceTarget
	bestLen := -1

	for _, name := range names {
		t := wr.Services[name]
		if t.Route == "" {
			continue
		}
		if t.Route == "/" {
			if bestLen < 1 {
				best = t
				bestLen = 1
			}
			continue
		}
		prefix := strings.TrimRight(t.Route, "/")
		if underPath(r.URL.Path, prefix) {
			if len(prefix) > bestLen {
				best = t
				bestLen = len(prefix)
			}
		}
	}
	if bestLen >= 0 {
		return best, true
	}

	// Fallback to the first non-HMR service, or first service alphabetically.
	for _, name := range names {
		if !wr.Services[name].HMR {
			return wr.Services[name], true
		}
	}
	return wr.Services[names[0]], true
}

func (s *Server) serveLoopbackInbox(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/_arboveil/inbox/")
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		writeProxyError(w, r, http.StatusNotFound, "INVALID_INBOX_ROUTE",
			"expected /_arboveil/inbox/<project>/<worktree>[/<path>]")
		return
	}
	project := strings.ToLower(parts[0])
	slug := strings.ToLower(parts[1])
	rest := ""
	if len(parts) == 3 {
		rest = parts[2]
	}
	hostKey := slug + "." + project

	s.mu.RLock()
	wr, ok := s.byHostKey[hostKey]
	var wtKey, wtSlug, wtProj string
	if ok && wr != nil {
		wtKey = wr.WorktreeKey
		wtSlug = wr.Slug
		wtProj = wr.Project
	}
	s.mu.RUnlock()

	if !ok || wr == nil {
		writeProxyError(w, r, http.StatusNotFound, "WORKTREE_NOT_REGISTERED",
			fmt.Sprintf("no active worktree registered for %s.%s", slug, project))
		return
	}
	if s.sinkMgr == nil {
		writeProxyError(w, r, http.StatusServiceUnavailable, "INBOX_DISABLED", "side-effect inbox sink is not enabled")
		return
	}

	r2 := new(http.Request)
	*r2 = *r
	u2 := *r.URL
	u2.Path = "/" + rest
	u2.RawPath = ""
	r2.URL = &u2
	s.sinkMgr.ServeHTTP(wtKey, wtSlug, wtProj, w, r2)
}

func writeProxyError(w http.ResponseWriter, r *http.Request, status int, code aperr.Code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     false,
		"code":   code,
		"reason": msg,
	})
}

func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// captureResponseWriter records status and a bounded error body snippet while preserving http.Flusher and http.Hijacker for SSE and WebSockets.
type captureResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	buf         bytes.Buffer
}

func (w *captureResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	if w.status >= 400 && w.buf.Len() < maxSnippetBytes {
		rem := maxSnippetBytes - w.buf.Len()
		if len(p) > rem {
			_, _ = w.buf.Write(p[:rem])
		} else {
			_, _ = w.buf.Write(p)
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *captureResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *captureResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying ResponseWriter does not support hijacking")
	}
	return h.Hijack()
}

func (w *captureResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

var _ io.Writer = (*captureResponseWriter)(nil)
