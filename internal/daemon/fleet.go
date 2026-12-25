package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/supervisor"
)

type Item struct {
	PreviewState string `json:"preview_state"`
	state.WorktreeRecord
	Dirty             bool                       `json:"dirty"`
	Merged            bool                       `json:"merged"`
	Checked           time.Time                  `json:"git_checked_at,omitzero"`
	Services          []supervisor.ServiceStatus `json:"services"`
	BrowserProfileDir string                     `json:"browser_profile_dir"`
}
type Fleet struct {
	Recent5xx   []proxy.TraceEntry `json:"recent_5xx"`
	InboxUnread int                `json:"inbox_unread"`
	Worktrees   []Item             `json:"worktrees"`
	Reaped      []ReapedWorktree   `json:"reaped"`
	ProxyPort   int                `json:"proxy_port"`
	PID         int                `json:"pid"`
}
type Query struct {
	Project, Path string
	Refresh       bool
}

func Worktrees(ctx context.Context, home string, port int, q Query) (Fleet, error) {
	var out Fleet
	e := request(ctx, home, port, "/worktrees", q, &out)
	return out, e
}

func (d *Daemon) handleWorktrees(w http.ResponseWriter, r *http.Request) {
	var q Query
	if json.NewDecoder(r.Body).Decode(&q) != nil {
		http.Error(w, "invalid query", 400)
		return
	}
	out := Fleet{PID: d.meta.PID, ProxyPort: d.meta.ProxyPort, Worktrees: []Item{}}
	if q.Path == "" {
		out.Reaped = d.RunGC(r.Context())
	}
	records, e := d.store.ListWorktrees(q.Project)
	if e != nil {
		d.failure(w, e)
		return
	}
	for _, rec := range records {
		if q.Path != "" && q.Path != rec.WorktreePath {
			continue
		}
		if q.Path != "" {
			out.InboxUnread = d.sinkMgr.Unread(q.Path)
			out.Recent5xx = []proxy.TraceEntry{}
			for _, tr := range d.proxySrv.Traces(q.Path, true, 200) {
				if tr.Status >= 500 && tr.Status < 600 {
					out.Recent5xx = append(out.Recent5xx, tr)
					if len(out.Recent5xx) == 5 {
						break
					}
				}
			}
		}
		services := d.supMgr.ServiceStatuses(rec.WorktreePath)
		for i := range services {
			services[i].ReadyURL = d.masker.Scrub(services[i].ReadyURL)
		}
		if rec.WorktreePath == rec.MainRepoPath {
			rec.DBName = ""
		}
		out.Worktrees = append(out.Worktrees, Item{WorktreeRecord: rec, PreviewState: d.proxySrv.PreviewState(rec.WorktreePath), Services: services, BrowserProfileDir: filepath.Join(rec.WorktreePath, ".arboveil", "browser-profile")})
	}
	var background []func()
	if q.Path == "" {
		var wg sync.WaitGroup
		background = make([]func(), len(out.Worktrees))
		for i := range out.Worktrees {
			wg.Go(func() { background[i] = d.checkGit(r.Context(), &out.Worktrees[i], q.Refresh) })
		}
		wg.Wait()
	}
	writeJSON(w, 200, out)
	if q.Path == "" && !q.Refresh {
		// net/http cancels the request before flushing its final buffered bytes.
		// Deliver the cached list before the refresh workers start spawning Git.
		_ = http.NewResponseController(w).Flush()
	}
	var pending []func()
	for _, check := range background {
		if check != nil {
			pending = append(pending, check)
		}
	}
	if len(pending) > 0 {
		// One worker runs the checks after the request ends: starting every
		// worktree's Git processes together delays callers on Windows, where
		// process start-up is expensive.
		go func() {
			<-r.Context().Done()
			for _, check := range pending {
				check()
			}
		}()
	}
}

type gitSnapshot struct {
	sync.Mutex
	at               time.Time
	dirty, merged    bool
	branch           string
	checking         chan struct{}
	cancelBackground context.CancelFunc
}

func (d *Daemon) checkGit(ctx context.Context, it *Item, refresh bool) func() {
	snap := &d.session(it.WorktreePath).git
	if info, e := gitwt.Detect(it.WorktreePath); e == nil {
		it.Branch = info.Branch
	}
	for {
		snap.Lock()
		checking := snap.checking
		if !refresh {
			if snap.branch == it.Branch {
				it.Dirty, it.Merged, it.Checked = snap.dirty, snap.merged, snap.at
			}
			if checking == nil && (it.Checked.IsZero() || time.Since(it.Checked) > time.Second) {
				snap.checking = make(chan struct{})
				claimCtx, cancel := context.WithCancel(d.gitContext)
				snap.cancelBackground = cancel
				item := *it
				snap.Unlock()
				// The timeout starts when the check runs, not when it is
				// queued, and the mutex keeps background Git to one process
				// at a time across all requests.
				return func() {
					defer cancel()
					d.backgroundGit.Lock()
					defer d.backgroundGit.Unlock()
					checkCtx, stop := context.WithTimeout(claimCtx, 15*time.Second)
					defer stop()
					snap.update(checkCtx, item, false)
				}
			}
			snap.Unlock()
			return nil
		}
		if checking == nil {
			snap.checking = make(chan struct{})
			snap.Unlock()
			it.Dirty, it.Merged, it.Checked = snap.update(ctx, *it, true)
			return nil
		}
		if snap.cancelBackground != nil {
			snap.cancelBackground()
		}
		snap.Unlock()
		select {
		case <-checking:
		case <-ctx.Done():
			return nil
		}
	}
}

func (snap *gitSnapshot) update(ctx context.Context, it Item, parallel bool) (bool, bool, time.Time) {
	var dirty, merged bool
	var dirtyErr error
	if parallel {
		var wg sync.WaitGroup
		wg.Go(func() { dirty, dirtyErr = gitwt.IsDirty(ctx, it.WorktreePath) })
		merged = gitwt.IsBranchMerged(ctx, it.MainRepoPath, it.Branch)
		wg.Wait()
	} else {
		dirty, dirtyErr = gitwt.IsDirty(ctx, it.WorktreePath)
		merged = gitwt.IsBranchMerged(ctx, it.MainRepoPath, it.Branch)
	}
	snap.Lock()
	defer snap.Unlock()
	close(snap.checking)
	snap.checking = nil
	snap.cancelBackground = nil
	if ctx.Err() != nil || dirtyErr != nil {
		return false, false, time.Time{}
	}
	snap.dirty, snap.merged, snap.branch, snap.at = dirty, merged, it.Branch, time.Now()
	return dirty, merged, snap.at
}

func Collect(ctx context.Context, home string, port, keep int) ([]string, error) {
	var removed []string
	e := request(ctx, home, port, "/deps/gc", keep, &removed)
	return removed, e
}

func (d *Daemon) handleDepsGC(w http.ResponseWriter, r *http.Request) {
	var keep int
	if json.NewDecoder(r.Body).Decode(&keep) != nil || keep < 0 {
		http.Error(w, "invalid retention", 400)
		return
	}
	d.RunGC(r.Context())
	removed, e := d.collectPools(keep, false)
	if e != nil {
		d.failure(w, e)
		return
	}
	writeJSON(w, 200, removed)
}

func (d *Daemon) collectPools(keep int, automatic bool) ([]string, error) {
	var sizes deps.PoolSizes
	if automatic {
		var e error
		sizes, e = deps.MeasurePools(d.opts.HomeDir)
		if e != nil {
			return nil, e
		}
	}
	d.pools.Lock()
	defer d.pools.Unlock()
	wts, e := d.store.ListWorktrees("")
	if e != nil {
		return nil, e
	}
	var roots []string
	for _, wt := range wts {
		roots = append(roots, wt.WorktreePath)
	}
	access, pins, e := d.store.Pools()
	if e != nil {
		return nil, e
	}
	var removed []string
	if automatic {
		removed, e = deps.Prune(d.opts.HomeDir, roots, access, pins, sizes)
	} else {
		removed, e = deps.Evict(d.opts.HomeDir, roots, keep, access, pins)
	}
	for _, name := range removed {
		if err := d.store.ForgetPool(name); err != nil && e == nil {
			e = err
		}
	}
	if e != nil {
		return nil, e
	}
	return removed, nil
}

func (d *Daemon) drop(ctx context.Context, wt state.WorktreeRecord) error {
	if wt.DBName == "" || gitwt.PathEqual(wt.WorktreePath, wt.MainRepoPath) {
		return nil
	}
	src, e := d.store.Source(wt.WorktreePath)
	if e != nil {
		return e
	}
	cfg := config.DatabaseConfig{Mode: wt.DBMode, EnvKey: src.Key}
	if src.ExplicitDSN {
		c, _, e := config.Load(wt.WorktreePath, wt.MainRepoPath, src.ConfigPath)
		if e != nil {
			return e
		}
		cfg.DSN = c.Database.DSN
	}
	env := envfile.Load(wt.MainRepoPath, src.Files, d.masker)
	o := db.Options{Config: cfg, Project: wt.Project, Slug: wt.Slug, MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath, MainEnv: env}
	endpoint, e := db.Endpoint(o)
	if e != nil {
		return e
	}
	if e := d.own(&o, src.Files, src.ConfigPath); e != nil {
		return e
	}
	if src.StandbySlug != "" && config.DatabaseMode(wt.DBMode) == "mysql" {
		o.Slug = src.StandbySlug
	}
	name, path, _ := db.ResolveTarget(o)
	if name != wt.DBName || path != wt.DBPath || src.Endpoint != "" && src.Endpoint != endpoint || endpoint != "" && len(env) == 0 && cfg.DSN == "" {
		return fmt.Errorf("cannot verify original database target for %s; restore its connection settings", wt.Slug)
	}
	return db.Drop(ctx, o, wt.DBName, wt.DBPath)
}

func (d *Daemon) remove(ctx context.Context, wt state.WorktreeRecord, orphan bool) ([]string, error) {
	out, e := d.removeLease(ctx, wt, orphan)
	return out.Unlinked, e
}

func (d *Daemon) removeLease(ctx context.Context, wt state.WorktreeRecord, orphan bool) (CleanResult, error) {
	var out CleanResult
	s := d.session(wt.WorktreePath)
	s.Lock()
	defer s.Unlock()
	current, e := d.store.GetWorktree(wt.WorktreePath)
	if e != nil || current == nil {
		return out, e
	}
	if current.UpdatedAt != wt.UpdatedAt {
		return out, fmt.Errorf("lease changed during cleanup")
	}
	if orphan {
		if _, e := os.Stat(wt.WorktreePath); e != nil && !os.IsNotExist(e) {
			return out, e
		} else if e == nil {
			if !gitwt.MissingAdmin(wt.WorktreePath, wt.MainRepoPath) {
				return out, fmt.Errorf("worktree still present")
			}
		}
	}
	if e = d.standbys.CancelWorktree(wt.WorktreePath); e != nil {
		return out, e
	}
	d.disarm(s)
	s.forgetHydration()
	s.running = [32]byte{}
	if e = d.supMgr.StopWorktree(wt.WorktreePath); e != nil {
		return out, e
	}
	d.proxySrv.RemoveWorktree(wt.WorktreePath)
	if e = d.drop(ctx, wt); e != nil {
		return out, e
	}
	if !orphan || gitwt.MissingAdmin(wt.WorktreePath, wt.MainRepoPath) {
		cfg, _, _ := config.Load(wt.WorktreePath, wt.MainRepoPath, "")
		if cfg == nil {
			cfg = &config.Config{}
		}
		out.Unlinked, e = deps.CleanWorktree(wt.WorktreePath, wt.MainRepoPath, cfg)
		if e != nil {
			return out, e
		}
	}
	// The lease still holds the database here, so no other worktree can be given it mid-flush.
	// Background collection of an orphan deletes no Redis data.
	if !orphan {
		if current.RedisDB > 0 && d.pinned(current.RedisEndpoint, "", nil)[current.RedisDB] {
			out.RedisFlush = "skipped: a command started by arboveil exec is still running"
		} else {
			out.RedisFlush = d.flushRedis(ctx, *current)
		}
	}
	d.sinkMgr.RemoveWorktree(wt.WorktreePath)
	out.DBName = wt.DBName
	return out, d.store.DeleteWorktree(wt.WorktreePath)
}
