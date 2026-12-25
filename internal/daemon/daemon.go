package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/sink"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// protocol rises when an older daemon would carry out a request wrongly.
const protocol = 2

// Meta is written to <ARBOVEIL_HOME>/daemon.json so CLI invocations locate and authenticate to the running daemon.
type Meta struct {
	PID         int    `json:"pid"`
	ControlAddr string `json:"control_addr"`
	ProxyPort   int    `json:"proxy_port"`
	Token       string `json:"token"`
	StartedAt   string `json:"started_at"`
	Protocol    int    `json:"protocol,omitempty"`
}

// Options configures a daemon instance.
type Options struct {
	HomeDir     string
	ProxyPort   int
	IdleTimeout time.Duration
	GCInterval  time.Duration
}

// Daemon hosts the *.localhost reverse proxy, Flight Recorder, process supervisor, SMTP/webhook sink, SQLite WAL state, and orphan GC.
type Daemon struct {
	standbys db.Standbys
	writer   *os.File
	active   int
	closing  bool
	sessions sync.Map
	// pins holds an *execPin per running arboveil exec command.
	pins sync.Map
	// redisGrants is held from reading the leases to storing a new one.
	redisGrants sync.Mutex
	previews    atomic.Int64
	// live holds each armed *preview, so the limit can be applied across
	// sessions without reading fields their locks guard.
	live        sync.Map
	maxPreviews int
	settling    sync.Mutex
	overLimit   atomic.Bool
	// execs holds an *execUse per command whose worktree may send mail.
	execs      sync.Map
	pools      sync.RWMutex
	dbGC       sync.Mutex
	opts       Options
	store      *state.Store
	masker     *redact.Masker
	sinkMgr    *sink.Manager
	supMgr     *supervisor.Manager
	proxySrv   *proxy.Server
	controlLn  net.Listener
	controlSrv *http.Server
	meta       Meta

	mu           sync.Mutex
	lastActivity time.Time
	stopOnce     sync.Once
	stopCh       chan struct{}
	stopping     chan struct{}
	gitContext   context.Context
	cancelGit    context.CancelFunc

	provisionDB  func(context.Context, db.Options, bool) (*db.Result, error)
	stopWorktree func(string) error

	// backgroundGit keeps post-response Git checks to one process at a time
	// across requests, because Windows process start-up is expensive.
	backgroundGit sync.Mutex
}

// MetaPath returns the path to daemon.json inside homeDir.
func MetaPath(homeDir string) string {
	return filepath.Join(homeDir, "daemon.json")
}

// CheckState inspects state.db read-only without initializing a writer.
func CheckState(ctx context.Context, home string) error {
	return state.Check(ctx, home)
}

// Start boots the daemon and begins serving proxy and control endpoints.
func Start(opts Options) (*Daemon, error) {
	if opts.HomeDir == "" {
		h, err := config.DefaultHome()
		if err != nil {
			return nil, err
		}
		opts.HomeDir = h
	}
	if opts.ProxyPort <= 0 {
		opts.ProxyPort = config.DefaultProxyPort
	}
	if opts.GCInterval <= 0 {
		opts.GCInterval = 30 * time.Second
	}

	// Keep ownership until shutdown, even when two foreground daemons choose different proxy ports.
	if e := os.MkdirAll(opts.HomeDir, 0700); e != nil {
		return nil, e
	}
	writer, e := os.OpenFile(filepath.Join(opts.HomeDir, "writer.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	owned := false
	defer func() {
		if !owned {
			writer.Close()
		}
	}()
	if e = lockWriter(writer); e != nil {
		return nil, fmt.Errorf("cannot acquire exclusive daemon ownership: %w", e)
	}
	maxPreviews, err := config.MaxActivePreviews(opts.HomeDir)
	if err != nil {
		return nil, aperr.Wrap(err, "CONFIG_INVALID_MAX_PREVIEWS", err.Error(),
			"set max_active_previews in config.toml under the arboveil home, or ARBOVEIL_MAX_ACTIVE_PREVIEWS, to 0 or more")
	}
	store, err := state.Open(opts.HomeDir)
	if err != nil {
		return nil, err
	}

	// An exec that is cancelled keeps a daemon that one of its processes started.
	// Only one launched to run on its own: a --foreground daemon is a command.
	if os.Getenv(supervisor.DetachedEnv) != "" {
		_ = os.Unsetenv(supervisor.DetachedEnv)
		if err := supervisor.DeclareIndependent(); err != nil {
			_ = store.Close()
			return nil, err
		}
	}

	// Queued before anything below deletes the rows that name them.
	if err := reapOrphans(store); err != nil {
		_ = store.Close()
		return nil, err
	}

	masker := redact.NewMasker()
	sinkMgr := sink.NewManager(masker)
	supMgr := supervisor.NewManager(masker)
	proxySrv := proxy.New(opts.ProxyPort, sinkMgr, supMgr, masker)

	actualProxyPort, err := proxySrv.Start()
	if err != nil {
		_ = store.Close()
		return nil, aperr.Wrap(err, "PROXY_BIND_FAILED",
			fmt.Sprintf("failed to bind *.localhost reverse proxy on port %d: %v", opts.ProxyPort, err),
			fmt.Sprintf("stop the process using port %d or set ARBOVEIL_PROXY_PORT", opts.ProxyPort))
	}

	controlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = proxySrv.Shutdown(context.Background())
		_ = store.Close()
		return nil, err
	}

	var tokBytes [32]byte
	_, _ = rand.Read(tokBytes[:])
	token := hex.EncodeToString(tokBytes[:])

	gitCtx, cancelGit := context.WithCancel(context.Background())
	owned = true
	d := &Daemon{writer: writer,
		opts:         opts,
		store:        store,
		maxPreviews:  maxPreviews,
		masker:       masker,
		sinkMgr:      sinkMgr,
		supMgr:       supMgr,
		provisionDB:  db.Provision,
		stopWorktree: supMgr.StopWorktree,
		proxySrv:     proxySrv,
		controlLn:    controlLn,
		lastActivity: time.Now(),
		stopCh:       make(chan struct{}),
		stopping:     make(chan struct{}),
		gitContext:   gitCtx,
		cancelGit:    cancelGit,
		meta: Meta{
			PID:         os.Getpid(),
			ControlAddr: controlLn.Addr().String(),
			ProxyPort:   actualProxyPort,
			Token:       token,
			StartedAt:   time.Now().UTC().Format(time.RFC3339Nano),
			Protocol:    protocol,
		},
	}

	sinkMgr.BeginCapture = d.beginActivity
	mux := http.NewServeMux()
	mux.HandleFunc(holdPath, d.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		release, ok := d.pinRequest(w, r)
		if !ok {
			return
		}
		defer release()
		if http.NewResponseController(w).Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
		case <-d.stopping:
		}
	}))
	mux.HandleFunc(guardPath, d.requireAuth(d.handleExecGuard))
	mux.HandleFunc("/health", d.handleHealth)
	mux.HandleFunc("/db/reset", d.requireAuth(d.handleReset))
	mux.HandleFunc("/redis/flush", d.requireAuth(d.handleRedisFlush))
	mux.HandleFunc("/hydrate", d.requireAuth(d.handleHydrate))
	mux.HandleFunc("/hydrate/env", d.requireAuth(d.handleHydratedEnv))
	mux.HandleFunc("/worktree/down", d.requireAuth(d.handleDown))
	mux.HandleFunc("/worktree/clean", d.requireAuth(d.handleClean))
	mux.HandleFunc("/worktree/logs", d.requireAuth(d.handleLogs))
	mux.HandleFunc("/worktree/trace", d.requireAuth(d.handleTrace))
	mux.HandleFunc("/worktree/inbox", d.requireAuth(d.handleInbox))
	mux.HandleFunc("/worktree/inbox/clear", d.requireAuth(d.handleInboxClear))
	mux.HandleFunc("/worktree/services", d.requireAuth(d.handleServices))
	mux.HandleFunc("/worktrees", d.requireAuth(d.handleWorktrees))
	mux.HandleFunc("/deps/gc", d.requireAuth(d.handleDepsGC))
	mux.HandleFunc("/db/gc", d.requireAuth(d.handleDBGC))
	mux.HandleFunc("/gc", d.requireAuth(d.handleGC))
	mux.HandleFunc("/shutdown", d.requireAuth(d.handleShutdown))

	d.controlSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Re-register existing worktrees from state.db so inbox routes work immediately after a daemon restart.
	if existing, lerr := store.ListWorktrees(""); lerr != nil {
		_ = controlLn.Close()
		d.Shutdown()
		return nil, lerr
	} else {
		// Mail listeners are bound when a worktree is next used, never at boot.
		for _, wt := range existing {
			proxySrv.RegisterWorktree(wt.WorktreePath, wt.Project, wt.Slug)
			wt.Origin = fmt.Sprintf("http://%s.%s.localhost:%d", wt.Slug, wt.Project, actualProxyPort)
			wt.InboxURL = fmt.Sprintf("http://inbox.%s.%s.localhost:%d", wt.Slug, wt.Project, actualProxyPort)
			_, e := store.UpsertWorktree(context.Background(), wt)
			if e == nil {
				e = store.DeleteServices(wt.WorktreePath)
			}
			if e != nil {
				_ = controlLn.Close()
				d.Shutdown()
				return nil, e
			}
		}
	}

	if err := d.writeMeta(); err != nil {
		_ = controlLn.Close()
		d.Shutdown()
		return nil, err
	}

	go func() {
		_ = d.controlSrv.Serve(controlLn)
	}()
	go d.gcLoop()
	if opts.IdleTimeout > 0 {
		go d.idleLoop()
	}

	return d, nil
}

// RunUntilSignal blocks until SIGINT/SIGTERM or Shutdown() is called.
func (d *Daemon) RunUntilSignal() {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case <-sigCh:
		d.Shutdown()
	case <-d.stopCh:
	}
}

// Meta returns the daemon's runtime metadata.
func (d *Daemon) Meta() Meta {
	return d.meta
}

// Shutdown stops all supervised process trees, proxy, SMTP sinks, control server, and removes daemon.json.
func (d *Daemon) Shutdown() {
	d.stopOnce.Do(func() {
		defer close(d.stopCh)
		defer d.writer.Close()
		d.mu.Lock()
		d.closing = true
		close(d.stopping)
		d.mu.Unlock()
		d.cancelGit()
		d.sessions.Range(func(_, v any) bool {
			s := v.(*session)
			s.Lock()
			d.disarm(s)
			s.Unlock()
			return true
		})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = d.proxySrv.Shutdown(ctx)
		if d.controlSrv != nil {
			_ = d.controlSrv.Shutdown(ctx)
		}
		d.standbys.Close()
		d.supMgr.StopAll()
		d.sinkMgr.Close()
		_ = d.store.Close()
		// Remove daemon.json only if it still points to our own PID.
		if cur, err := ReadMeta(d.opts.HomeDir); err == nil && cur.PID == d.meta.PID {
			_ = os.Remove(MetaPath(d.opts.HomeDir))
		}
	})
}

func (d *Daemon) writeMeta() error {
	if err := os.MkdirAll(d.opts.HomeDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d.meta, "", "  ")
	if err != nil {
		return err
	}
	tmp := MetaPath(d.opts.HomeDir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, MetaPath(d.opts.HomeDir))
}

// ReadMeta loads daemon.json from homeDir.
func ReadMeta(homeDir string) (*Meta, error) {
	b, err := os.ReadFile(MetaPath(homeDir))
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (d *Daemon) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {

		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(d.meta.Token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "UNAUTHORIZED", "reason": "invalid daemon token"})
			return
		}
		done := d.beginActivity()
		if done == nil {
			http.Error(w, "daemon shutting down", 503)
			return
		}
		defer done()
		if cleanupRPC(r.URL.Path) {
			// Finish destructive work even if the caller disconnects before the reply.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), cleanupTimeout)
			defer cancel()
			r = r.WithContext(ctx)
		}
		next(w, r)
	}
}

func (d *Daemon) beginActivity() func() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return nil
	}
	d.active++
	return func() { d.mu.Lock(); d.active--; d.lastActivity = time.Now(); d.mu.Unlock() }
}

const cleanupTimeout = 10 * time.Minute

func cleanupRPC(path string) bool {
	switch path {
	case "/db/reset", "/gc", "/worktree/clean", "/worktrees", "/deps/gc", "/db/gc":
		return true
	}
	return false
}

func (d *Daemon) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"pid":               d.meta.PID,
		"proxy_port":        d.meta.ProxyPort,
		"control_addr":      d.meta.ControlAddr,
		"running_worktrees": d.supMgr.RunningWorktreeCount(),
		"active_routes":     d.proxySrv.ActiveWorktreeCount(),
		"started_at":        d.meta.StartedAt,
	})
}

// The worktree session stays locked from hydration through readiness and route publication.
func (d *Daemon) start(ctx context.Context, session *session, h *Hydration, opts HydrateOptions, wake bool) ([]supervisor.ServiceStatus, bool, error) {
	wtKey := h.Worktree.WorktreePath
	signature, _ := json.Marshal([]any{h.Config, h.MergedEnv, h.Worktree.Slug})
	key := sha256.Sum256(signature)
	if !opts.Restart && session.running == key {
		statuses := d.supMgr.ServiceStatuses(wtKey)
		ready := len(statuses) == len(h.Config.Services)
		for _, st := range statuses {
			ready = ready && st.Status == "running"
		}
		if ready {
			if len(statuses) > 0 && !wake {
				d.arm(session, h, opts)
			}
			return statuses, true, nil
		}
	}
	// Keep StartWorktree's dependency check ahead of any destructive cleanup.
	if _, err := h.Config.ServiceOrder(); err != nil {
		return nil, false, err
	}
	session.running = [32]byte{}
	if !wake {
		d.disarm(session)
	}
	if session.preview == nil {
		d.proxySrv.ClearServices(wtKey)
	}
	if err := d.stopAndDeleteServices(wtKey); err != nil {
		return nil, false, err
	}
	// Free memory before starting more. settlePreviews covers what is busy now.
	if d.maxPreviews > 0 && len(h.Config.Services) > 0 && idleAfter(h.Config) > 0 {
		d.trimPreviews(session, true)
	}
	for k, v := range h.MergedEnv {
		d.masker.AddEnv(k, v)
	}
	timeout := time.Duration(opts.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	statuses, err := d.supMgr.StartWorktree(ctx, supervisor.StartOptions{
		WorktreeKey:  wtKey,
		WorktreePath: wtKey,
		Project:      h.Config.Project,
		Slug:         h.Worktree.Slug,
		ProxyPort:    d.meta.ProxyPort,
		Config:       h.Config,
		BaseEnv:      h.MergedEnv,
		Main:         h.Worktree.IsMain,
		Timeout:      timeout,
	})
	if err != nil {
		return nil, false, err
	}
	session.running = key
	// Install the activity gate before any new route can accept a long-lived stream.
	if !wake && len(statuses) > 0 {
		d.arm(session, h, opts)
	}
	for _, st := range statuses {
		d.proxySrv.SetServiceRoute(wtKey, h.Config.Project, h.Worktree.Slug, st.Name, st.Port, st.Route, st.HMR, h.Config.Services[st.Name].HMRPaths...)
		if e := d.store.UpsertService(state.ServiceRecord{
			WorktreePath: wtKey,
			Name:         st.Name,
			PID:          st.PID,
			Port:         st.Port,
			Route:        st.Route,
			HMR:          st.HMR,
			Origin:       st.Origin,
			ReadyURL:     st.ReadyURL,
			Status:       st.Status,
			StartedAt:    st.StartedAt,
			Identity:     st.Identity,
		}); e != nil {
			session.running = [32]byte{}
			if !wake {
				d.disarm(session)
				d.proxySrv.ClearServices(wtKey)
			} else {
				d.proxySrv.FreezeTraces(wtKey)
			}
			if rollback := d.stopAndDeleteServices(wtKey); rollback != nil {
				reason := fmt.Sprintf("failed to register service: %v; rollback: %s", e, rollback.Reason)
				return nil, false, aperr.Wrap(errors.Join(e, rollback), rollback.Code,
					d.masker.Scrub(reason), rollback.FixCommand).WithDetails(map[string]any{
					"stage": rollback.Details["stage"],
				})
			}
			return nil, false, e
		}
	}
	return statuses, false, nil
}

type worktreeOnlyReq struct {
	WorktreePath string `json:"worktree_path"`
}

func (d *Daemon) handleDown(w http.ResponseWriter, r *http.Request) {
	var req worktreeOnlyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "BAD_REQUEST", "reason": err.Error()})
		return
	}
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	session := d.session(wtKey)
	session.Lock()
	defer session.Unlock()
	d.disarm(session)
	session.running = [32]byte{}
	d.proxySrv.ClearServices(wtKey)
	d.sinkMgr.UnbindSMTP(wtKey)
	if err := d.stopAndDeleteServices(wtKey); err != nil {
		d.failure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "worktree": wtKey, "stopped": true})
}

func (d *Daemon) stopAndDeleteServices(wtKey string) *aperr.Error {
	if err := d.stopWorktree(wtKey); err != nil {
		return aperr.Wrap(err, "SERVICE_STOP_FAILED",
			fmt.Sprintf("failed to stop services for worktree %s: %v", wtKey, err),
			"arboveil doctor --json && arboveil down --json").WithDetails(map[string]any{
			"worktree": wtKey,
			"stage":    "stop_worktree",
		})
	}
	if err := d.store.DeleteServices(wtKey); err != nil {
		return aperr.Wrap(err, "STATE_DELETE_SERVICES_FAILED",
			fmt.Sprintf("failed to clear service records for worktree %s: %v", wtKey, err),
			"arboveil doctor --json && arboveil down --json").WithDetails(map[string]any{
			"worktree": wtKey,
			"stage":    "delete_services",
		})
	}
	return nil
}

func (d *Daemon) handleClean(w http.ResponseWriter, r *http.Request) {
	var req worktreeOnlyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "BAD_REQUEST", "reason": err.Error()})
		return
	}
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	wt, e := d.store.GetWorktree(wtKey)
	if e != nil {
		d.failure(w, e)
		return
	}
	var out CleanResult
	if wt != nil {
		out, e = d.removeLease(r.Context(), *wt, false)
		if e != nil {
			d.failure(w, e)
			return
		}
	}
	writeJSON(w, 200, out)
}

func (d *Daemon) handleLogs(w http.ResponseWriter, r *http.Request) {
	wtKey := gitwt.NormalizePath(r.URL.Query().Get("worktree"))
	svc := r.URL.Query().Get("service")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = 100
	}
	stderrOnly := r.URL.Query().Get("stderr") == "true"
	lines := d.supMgr.Logs(wtKey, svc, tail, stderrOnly)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": lines})
}

func (d *Daemon) handleTrace(w http.ResponseWriter, r *http.Request) {
	wtKey := gitwt.NormalizePath(r.URL.Query().Get("worktree"))
	errorsOnly := r.URL.Query().Get("errors") == "true"
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	entries := d.proxySrv.Traces(wtKey, errorsOnly, limit)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "traces": entries})
}

func (d *Daemon) handleInbox(w http.ResponseWriter, r *http.Request) {
	wtKey := gitwt.NormalizePath(r.URL.Query().Get("worktree"))
	msgs := d.sinkMgr.ReadMessages(wtKey)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"smtp_port": d.sinkMgr.SMTPPort(wtKey),
		"messages":  msgs,
	})
}

func (d *Daemon) handleInboxClear(w http.ResponseWriter, r *http.Request) {
	var req worktreeOnlyReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	d.sinkMgr.Clear(wtKey)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": true})
}

func (d *Daemon) handleServices(w http.ResponseWriter, r *http.Request) {
	wtKey := gitwt.NormalizePath(r.URL.Query().Get("worktree"))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"services": d.supMgr.ServiceStatuses(wtKey),
	})
}

func (d *Daemon) handleGC(w http.ResponseWriter, r *http.Request) {
	reaped := d.RunGC(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"reaped": reaped,
	})
}

func (d *Daemon) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopping": true})
	go d.Shutdown()
}

// ReapedWorktree records an orphaned worktree cleaned up by GC reconciliation.
type ReapedWorktree struct {
	WorktreePath string `json:"worktree_path"`
	Project      string `json:"project"`
	Slug         string `json:"slug"`
	Reason       string `json:"reason"`
}

// RunGC reconciles registered worktrees in state.db against Git metadata
// and filesystem existence, terminating orphaned Win32 Job Objects / POSIX groups, dropping ephemeral DBs, and evicting routes.
func (d *Daemon) RunGC(ctx context.Context) []ReapedWorktree {
	all, err := d.store.ListWorktrees("")
	if err != nil || len(all) == 0 {
		return []ReapedWorktree{}
	}

	// Cache Git metadata per main repo root.
	repoSets := make(map[string][]gitwt.WorktreeEntry)
	repoChecked := make(map[string]bool)

	var reaped []ReapedWorktree
	for _, wt := range all {
		orphanReason := ""
		if _, err := os.Stat(wt.WorktreePath); os.IsNotExist(err) {
			orphanReason = "worktree directory no longer exists"
		} else {
			if !repoChecked[wt.MainRepoPath] {
				repoChecked[wt.MainRepoPath] = true
				if entries, lerr := gitwt.ListWorktrees(wt.MainRepoPath); lerr == nil {
					repoSets[wt.MainRepoPath] = entries
				}
			}
			if entries, ok := repoSets[wt.MainRepoPath]; ok {
				found := false
				for _, e := range entries {
					if filepath.Clean(e.Path) == wt.WorktreePath && !e.Prunable {
						found = true
						break
					}
				}
				if !found {
					orphanReason = "missing Git worktree registration"
				}
			}
		}

		if orphanReason == "" {
			continue
		}

		if _, err := d.remove(ctx, wt, true); err != nil {
			continue
		}
		reaped = append(reaped, ReapedWorktree{
			WorktreePath: wt.WorktreePath,
			Project:      wt.Project,
			Slug:         wt.Slug,
			Reason:       orphanReason,
		})
	}
	return reaped
}

func (d *Daemon) gcLoop() {
	var nextPrune time.Time
	ticker := time.NewTicker(d.opts.GCInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			d.RunGC(context.Background())
			if time.Now().After(nextPrune) {
				if _, e := d.collectPools(0, true); e != nil {
					fmt.Fprintln(os.Stderr, "dependency pruning:", d.masker.Scrub(e.Error()))
				}
				if out, e := d.collectDatabases(d.gitContext, DBGCRequest{}, true); e != nil {
					fmt.Fprintln(os.Stderr, "database pruning:", d.masker.Scrub(e.Error()))
				} else {
					for _, skip := range out.Skipped {
						fmt.Fprintf(os.Stderr, "database pruning skipped %s: %s\n", skip.Name, skip.Reason)
					}
				}
				nextPrune = time.Now().Add(time.Hour)
			}
		}
	}
}

func (d *Daemon) idleLoop() {
	ticker := time.NewTicker(min(d.opts.IdleTimeout, 10*time.Second))
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if d.supMgr.RunningWorktreeCount() > 0 {
				continue
			}
			d.mu.Lock()
			idle := d.previews.Load() == 0 && d.active == 0 && time.Since(d.lastActivity) >= d.opts.IdleTimeout && d.supMgr.RunningWorktreeCount() == 0 && !d.sinkMgr.HasUnread()
			if idle {
				d.closing = true
			}
			d.mu.Unlock()
			if idle {
				d.Shutdown()
				return
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// reapOrphans stops the services an earlier daemon left running. One that cannot
// be stopped stays queued for the next start.
func reapOrphans(store *state.Store) error {
	queued, err := store.QueueOrphans()
	if err != nil {
		return err
	}
	orphans := make([]supervisor.Orphan, len(queued))
	for i, p := range queued {
		orphans[i] = supervisor.Orphan(p)
	}
	failed, err := supervisor.ReapOrphans(orphans)
	if err != nil {
		fmt.Fprintf(os.Stderr, "arboveil: could not stop every orphaned service: %v\n", err)
	}
	for _, o := range orphans {
		if !slices.Contains(failed, o) {
			if err := store.ForgetOrphan(state.Process(o)); err != nil {
				return err
			}
		}
	}
	return nil
}
