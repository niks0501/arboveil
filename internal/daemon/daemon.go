package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/sink"
	"github.com/niks0501/arboveil/internal/state"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// Meta is written to <ARBOVEIL_HOME>/daemon.json so CLI invocations locate and authenticate to the running daemon.
type Meta struct {
	PID         int    `json:"pid"`
	ControlAddr string `json:"control_addr"`
	ProxyPort   int    `json:"proxy_port"`
	Token       string `json:"token"`
	StartedAt   string `json:"started_at"`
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
}

// MetaPath returns the path to daemon.json inside homeDir.
func MetaPath(homeDir string) string {
	return filepath.Join(homeDir, "daemon.json")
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

	store, err := state.Open(opts.HomeDir)
	if err != nil {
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
			fmt.Sprintf("stop the process using port %d or set [proxy] port in arboveil.toml", opts.ProxyPort))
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

	d := &Daemon{
		opts:         opts,
		store:        store,
		masker:       masker,
		sinkMgr:      sinkMgr,
		supMgr:       supMgr,
		proxySrv:     proxySrv,
		controlLn:    controlLn,
		lastActivity: time.Now(),
		stopCh:       make(chan struct{}),
		meta: Meta{
			PID:         os.Getpid(),
			ControlAddr: controlLn.Addr().String(),
			ProxyPort:   actualProxyPort,
			Token:       token,
			StartedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", d.handleHealth)
	mux.HandleFunc("/worktree/register", d.requireAuth(d.handleRegisterWorktree))
	mux.HandleFunc("/worktree/up", d.requireAuth(d.handleUp))
	mux.HandleFunc("/worktree/down", d.requireAuth(d.handleDown))
	mux.HandleFunc("/worktree/clean", d.requireAuth(d.handleClean))
	mux.HandleFunc("/worktree/logs", d.requireAuth(d.handleLogs))
	mux.HandleFunc("/worktree/trace", d.requireAuth(d.handleTrace))
	mux.HandleFunc("/worktree/inbox", d.requireAuth(d.handleInbox))
	mux.HandleFunc("/worktree/inbox/clear", d.requireAuth(d.handleInboxClear))
	mux.HandleFunc("/worktree/services", d.requireAuth(d.handleServices))
	mux.HandleFunc("/gc", d.requireAuth(d.handleGC))
	mux.HandleFunc("/shutdown", d.requireAuth(d.handleShutdown))

	d.controlSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Re-register existing worktrees from state.db so inbox routes work immediately after a daemon restart.
	if existing, lerr := store.ListWorktrees(""); lerr == nil {
		for _, wt := range existing {
			proxySrv.RegisterWorktree(wt.WorktreePath, wt.Project, wt.Slug)
			if p, serr := sinkMgr.EnsureSMTP(wt.WorktreePath); serr == nil {
				wt.SMTPPort = p
				_, _ = store.UpsertWorktree(context.Background(), wt)
			}
		}
	}

	if err := d.writeMeta(); err != nil {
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
		close(d.stopCh)
		d.supMgr.StopAll()
		d.sinkMgr.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = d.proxySrv.Shutdown(ctx)
		if d.controlSrv != nil {
			_ = d.controlSrv.Shutdown(ctx)
		}
		_ = d.store.Close()
		// Remove daemon.json only if it still points to our own PID.
		if cur, err := ReadMeta(d.opts.HomeDir); err == nil && cur.PID == d.meta.PID {
			_ = os.Remove(MetaPath(d.opts.HomeDir))
		}
	})
}

func (d *Daemon) touch() {
	d.mu.Lock()
	d.lastActivity = time.Now()
	d.mu.Unlock()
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
		d.touch()
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(d.meta.Token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "UNAUTHORIZED", "reason": "invalid daemon token"})
			return
		}
		next(w, r)
	}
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

type registerWorktreeReq struct {
	WorktreePath string   `json:"worktree_path"`
	MainRepoPath string   `json:"main_repo_path"`
	Project      string   `json:"project"`
	Slug         string   `json:"slug"`
	Branch       string   `json:"branch"`
	DBMode       string   `json:"db_mode"`
	DBName       string   `json:"db_name"`
	DBPath       string   `json:"db_path"`
	GoldenPath   string   `json:"golden_path"`
	Secrets      []string `json:"secrets,omitempty"`
}

func (d *Daemon) handleRegisterWorktree(w http.ResponseWriter, r *http.Request) {
	var req registerWorktreeReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "BAD_REQUEST", "reason": err.Error()})
		return
	}
	for _, s := range req.Secrets {
		d.masker.Add(s)
	}
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	smtpPort, err := d.sinkMgr.EnsureSMTP(wtKey)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "SMTP_BIND_FAILED", "reason": err.Error()})
		return
	}

	origin := fmt.Sprintf("http://%s.%s.localhost:%d", req.Slug, req.Project, d.meta.ProxyPort)
	inboxURL := fmt.Sprintf("http://inbox.%s.%s.localhost:%d", req.Slug, req.Project, d.meta.ProxyPort)
	d.proxySrv.RegisterWorktree(wtKey, req.Project, req.Slug)

	rec, err := d.store.UpsertWorktree(r.Context(), state.WorktreeRecord{
		WorktreePath: wtKey,
		MainRepoPath: gitwt.NormalizePath(req.MainRepoPath),
		Project:      req.Project,
		Slug:         req.Slug,
		Branch:       req.Branch,
		Origin:       origin,
		InboxURL:     inboxURL,
		SMTPPort:     smtpPort,
		DBMode:       req.DBMode,
		DBName:       req.DBName,
		DBPath:       req.DBPath,
		GoldenPath:   req.GoldenPath,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "code": "STATE_WRITE_FAILED", "reason": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"worktree": rec,
	})
}

type upReq struct {
	WorktreePath string            `json:"worktree_path"`
	Project      string            `json:"project"`
	Slug         string            `json:"slug"`
	Config       config.Config     `json:"config"`
	BaseEnv      map[string]string `json:"base_env"`
	TimeoutSec   int               `json:"timeout_sec"`
}

func (d *Daemon) handleUp(w http.ResponseWriter, r *http.Request) {
	var req upReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "BAD_REQUEST", "reason": err.Error()})
		return
	}
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	for k, v := range req.BaseEnv {
		d.masker.AddEnv(k, v)
	}
	timeout := time.Duration(req.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	statuses, err := d.supMgr.StartWorktree(r.Context(), supervisor.StartOptions{
		WorktreeKey:  wtKey,
		WorktreePath: wtKey,
		Project:      req.Project,
		Slug:         req.Slug,
		ProxyPort:    d.meta.ProxyPort,
		Config:       &req.Config,
		BaseEnv:      req.BaseEnv,
		Timeout:      timeout,
	})
	if err != nil {
		ae := aperr.From(err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":          false,
			"code":        ae.Code,
			"reason":      d.masker.Scrub(ae.Reason),
			"fix_command": ae.FixCommand,
			"details":     ae.Details,
		})
		return
	}

	d.proxySrv.ClearServices(wtKey)
	_ = d.store.DeleteServices(wtKey)
	for _, st := range statuses {
		d.proxySrv.SetServiceRoute(wtKey, req.Project, req.Slug, st.Name, st.Port, st.Route, st.HMR)
		_ = d.store.UpsertService(state.ServiceRecord{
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
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"services": statuses,
	})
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
	_ = d.supMgr.StopWorktree(wtKey)
	d.proxySrv.ClearServices(wtKey)
	_ = d.store.DeleteServices(wtKey)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "worktree": wtKey, "stopped": true})
}

func (d *Daemon) handleClean(w http.ResponseWriter, r *http.Request) {
	var req worktreeOnlyReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "BAD_REQUEST", "reason": err.Error()})
		return
	}
	wtKey := gitwt.NormalizePath(req.WorktreePath)
	_ = d.supMgr.StopWorktree(wtKey)
	d.sinkMgr.RemoveWorktree(wtKey)
	d.proxySrv.RemoveWorktree(wtKey)
	_ = d.store.DeleteWorktree(wtKey)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "worktree": wtKey, "cleaned": true})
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
	msgs := d.sinkMgr.Messages(wtKey)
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
	go func() {
		time.Sleep(50 * time.Millisecond)
		d.Shutdown()
	}()
}

// ReapedWorktree records an orphaned worktree cleaned up by GC reconciliation.
type ReapedWorktree struct {
	WorktreePath string `json:"worktree_path"`
	Project      string `json:"project"`
	Slug         string `json:"slug"`
	Reason       string `json:"reason"`
}

// RunGC reconciles registered worktrees in state.db against `git worktree list --porcelain`
// and filesystem existence, terminating orphaned Win32 Job Objects / POSIX groups, dropping ephemeral DBs, and evicting routes.
func (d *Daemon) RunGC(ctx context.Context) []ReapedWorktree {
	all, err := d.store.ListWorktrees("")
	if err != nil || len(all) == 0 {
		return []ReapedWorktree{}
	}

	// Cache `git worktree list --porcelain` per main repo root.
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
					if gitwt.PathEqual(e.Path, wt.WorktreePath) && !e.Prunable {
						found = true
						break
					}
				}
				if !found {
					orphanReason = "absent from git worktree list --porcelain"
				}
			}
		}

		if orphanReason == "" {
			continue
		}

		_ = d.supMgr.StopWorktree(wt.WorktreePath)
		d.sinkMgr.RemoveWorktree(wt.WorktreePath)
		d.proxySrv.RemoveWorktree(wt.WorktreePath)

		// Best-effort drop of orphaned ephemeral DB and safe junction unlink if directory still partially exists.
		if cfg, _, cerr := config.Load(wt.WorktreePath, wt.MainRepoPath, ""); cerr == nil {
			mainEnv := map[string]string{}
			for _, rel := range cfg.Env.Files {
				if b, rerr := os.ReadFile(filepath.Join(wt.MainRepoPath, filepath.FromSlash(rel))); rerr == nil {
					for k, v := range envfile.Parse(string(b)).Map() {
						if _, ok := mainEnv[k]; !ok {
							mainEnv[k] = v
						}
					}
				}
			}
			_ = db.Drop(ctx, db.Options{
				MainRepoRoot: wt.MainRepoPath,
				WorktreeRoot: wt.WorktreePath,
				Project:      wt.Project,
				Slug:         wt.Slug,
				Config:       cfg.Database,
				MainEnv:      mainEnv,
			}, wt.DBName, wt.DBPath)
			_, _ = deps.CleanWorktree(wt.WorktreePath, wt.MainRepoPath, cfg)
		}

		_ = d.store.DeleteWorktree(wt.WorktreePath)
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
	ticker := time.NewTicker(d.opts.GCInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			d.RunGC(context.Background())
		}
	}
}

func (d *Daemon) idleLoop() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if d.supMgr.RunningWorktreeCount() > 0 {
				continue
			}
			wts, err := d.store.ListWorktrees("")
			if err == nil && len(wts) > 0 {
				continue
			}
			d.mu.Lock()
			idleFor := time.Since(d.lastActivity)
			d.mu.Unlock()
			if idleFor >= d.opts.IdleTimeout {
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
