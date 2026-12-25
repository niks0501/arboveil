package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// templateGrace keeps an unreferenced template for the next worktree with the same migrations.
const templateGrace = 24 * time.Hour

type DBGCRequest struct {
	KeepTemplates int  `json:"keep_templates"`
	DryRun        bool `json:"dry_run"`
}

type DBSkip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type DBGCResult struct {
	Removed []string `json:"removed"`
	Skipped []DBSkip `json:"skipped"`
}

// CollectDB removes templates, crashed staging databases and abandoned spares nothing refers to.
func CollectDB(ctx context.Context, home string, port int, q DBGCRequest) (DBGCResult, error) {
	var out DBGCResult
	err := request(ctx, home, port, "/db/gc", q, &out)
	return out, err
}

func (d *Daemon) handleDBGC(w http.ResponseWriter, r *http.Request) {
	var q DBGCRequest
	if json.NewDecoder(r.Body).Decode(&q) != nil || q.KeepTemplates < 0 {
		http.Error(w, "invalid retention", 400)
		return
	}
	out, err := d.collectDatabases(r.Context(), q, false)
	if err != nil {
		d.failure(w, err)
		return
	}
	writeJSON(w, 200, out)
}

// dbOwner tells this daemon's spares from those a stopped one left behind.
func (d *Daemon) dbOwner() string {
	return strconv.Itoa(d.meta.PID) + "@" + d.meta.StartedAt
}

func (d *Daemon) recordSpare(o db.Options, name string) error {
	endpoint, err := db.Endpoint(o)
	if err != nil {
		return err
	}
	base, err := db.BaseName(o)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(d.gitContext, 5*time.Second)
	defer cancel()
	return d.store.RecordWarm(ctx, endpoint, base, name, d.dbOwner())
}

func (d *Daemon) retireSpare(o db.Options, name string) error {
	endpoint, err := db.Endpoint(o)
	if err != nil {
		return err
	}
	// Spares are retired during shutdown, after the daemon's work is canceled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(d.gitContext), 5*time.Second)
	defer cancel()
	return d.store.ForgetWarm(ctx, endpoint, name)
}

// dbLedger keeps, for one server and base database, the record of what arboveil created there.
type dbLedger struct {
	d              *Daemon
	endpoint, base string
	// worktree is the checkout being provisioned, whose lease a used template is pinned to.
	worktree string
}

// context outlasts both the caller, who must not lose the record of a database already created, and
// shutdown, which cancels the daemon's work before its spares are dropped.
func (l dbLedger) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(l.d.gitContext), 5*time.Second)
}

func (l dbLedger) Created(name, identity string) error {
	ctx, cancel := l.context()
	defer cancel()
	return l.d.store.RecordOwned(ctx, l.endpoint, l.base, name, identity)
}

func (l dbLedger) Owns(name, identity string) (bool, error) {
	ctx, cancel := l.context()
	defer cancel()
	_, ok, err := l.d.store.Owned(ctx, l.endpoint, l.base, name, identity)
	return ok, err
}

func (l dbLedger) Built(template string) error {
	ctx, cancel := l.context()
	defer cancel()
	if template != "" {
		if err := l.d.store.TouchOwned(ctx, l.endpoint, template); err != nil {
			return err
		}
	}
	rec, err := l.d.store.GetWorktree(l.worktree)
	if err != nil || rec == nil {
		return err
	}
	return l.d.store.PinTemplate(ctx, l.worktree, l.endpoint, template)
}

func (l dbLedger) Forget(name string) error {
	ctx, cancel := l.context()
	defer cancel()
	return l.d.store.ForgetOwned(ctx, l.endpoint, name)
}

func (d *Daemon) own(o *db.Options) error {
	endpoint, err := db.Endpoint(*o)
	if err != nil || endpoint == "" {
		return err
	}
	base, err := db.BaseName(*o)
	if err != nil {
		return err
	}
	o.Ledger = dbLedger{d, endpoint, base, o.WorktreeRoot}
	return nil
}

// Only server databases leave others behind.
func (d *Daemon) trackTarget(ctx context.Context, o db.Options, src state.CleanupSource, mainRepo string) error {
	t, ok, err := targetFor(o, src, mainRepo)
	if err != nil || !ok {
		return err
	}
	return d.store.TrackDBTarget(ctx, t)
}

func targetFor(o db.Options, src state.CleanupSource, mainRepo string) (state.DBTarget, bool, error) {
	if src.Endpoint == "" {
		return state.DBTarget{}, false, nil
	}
	base, err := db.BaseName(o)
	if err != nil || base == "" {
		return state.DBTarget{}, false, err
	}
	return state.DBTarget{
		Endpoint: src.Endpoint, Base: base, Mode: o.Config.Mode, Project: o.Project, MainRepoPath: mainRepo,
		Key: src.Key, ConfigPath: src.ConfigPath, Files: src.Files, ExplicitDSN: src.ExplicitDSN,
	}, true, nil
}

// targetOptions rebuilds a target's connection from the main checkout's settings and refuses one that
// now names another server or database.
func (d *Daemon) targetOptions(t state.DBTarget) (db.Options, error) {
	cfg := config.DatabaseConfig{Mode: t.Mode, EnvKey: t.Key}
	if t.ExplicitDSN {
		c, _, err := config.Load(t.MainRepoPath, t.MainRepoPath, t.ConfigPath)
		if err != nil {
			return db.Options{}, err
		}
		cfg.DSN = c.Database.DSN
	}
	env := envfile.Load(t.MainRepoPath, t.Files, d.masker)
	o := db.Options{Config: cfg, Project: t.Project, MainRepoRoot: t.MainRepoPath, WorktreeRoot: t.MainRepoPath, MainEnv: env}
	endpoint, err := db.Endpoint(o)
	if err != nil {
		return o, err
	}
	base, err := db.BaseName(o)
	if err != nil {
		return o, err
	}
	if endpoint != t.Endpoint || base != t.Base || len(env) == 0 && cfg.DSN == "" {
		return o, fmt.Errorf("its connection settings no longer name the recorded server and database")
	}
	return o, d.own(&o)
}

// syncTargets returns the recorded targets and those of leases made before targets were tracked,
// recording the latter unless this is a preview.
func (d *Daemon) syncTargets(ctx context.Context, leases []state.WorktreeRecord, dryRun bool) ([]state.DBTarget, error) {
	known, err := d.store.DBTargets()
	if err != nil {
		return nil, err
	}
	for _, wt := range leases {
		if wt.DBName == "" || gitwt.PathEqual(wt.WorktreePath, wt.MainRepoPath) {
			continue
		}
		src, err := d.store.Source(wt.WorktreePath)
		if err != nil || src.Endpoint == "" || slices.ContainsFunc(known, func(t state.DBTarget) bool {
			return t.Endpoint == src.Endpoint && t.MainRepoPath == wt.MainRepoPath
		}) {
			continue
		}
		cfg := config.DatabaseConfig{Mode: wt.DBMode, EnvKey: src.Key}
		if src.ExplicitDSN {
			c, _, err := config.Load(wt.WorktreePath, wt.MainRepoPath, src.ConfigPath)
			if err != nil {
				continue
			}
			cfg.DSN = c.Database.DSN
		}
		env := envfile.Load(wt.MainRepoPath, src.Files, d.masker)
		slug := wt.Slug
		if src.StandbySlug != "" {
			slug = src.StandbySlug
		}
		o := db.Options{Config: cfg, Project: wt.Project, Slug: slug, MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath, MainEnv: env}
		if endpoint, err := db.Endpoint(o); err != nil || endpoint != src.Endpoint {
			continue
		}
		// The settings must still derive the lease's own database, or they now name another base.
		if name, _, _ := db.ResolveTarget(o); name != wt.DBName {
			continue
		}
		t, ok, err := targetFor(o, src, wt.MainRepoPath)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if !dryRun {
			if err := d.store.TrackDBTarget(ctx, t); err != nil {
				return nil, err
			}
		}
		known = append(known, t)
	}
	return known, nil
}

type dbTemplate struct {
	found db.Derived
	used  time.Time
}

func (d *Daemon) collectDatabases(ctx context.Context, q DBGCRequest, automatic bool) (DBGCResult, error) {
	out := DBGCResult{Removed: []string{}, Skipped: []DBSkip{}}
	d.dbGC.Lock()
	defer d.dbGC.Unlock()
	leases, err := d.store.ListWorktrees("")
	if err != nil {
		return out, err
	}
	targets, err := d.syncTargets(ctx, leases, q.DryRun)
	if err != nil {
		return out, err
	}
	referenced := map[string]bool{}
	for _, wt := range leases {
		referenced[wt.DBName] = true
	}
	for _, t := range targets {
		if err := d.collectTarget(ctx, t, q, automatic, referenced, &out); err != nil {
			out.Skipped = append(out.Skipped, DBSkip{Name: t.Base, Reason: d.masker.Scrub(err.Error())})
		}
	}
	return out, nil
}

func (d *Daemon) collectTarget(ctx context.Context, t state.DBTarget, q DBGCRequest, automatic bool, referenced map[string]bool, out *DBGCResult) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	o, err := d.targetOptions(t)
	if err != nil {
		return err
	}
	skip := func(name, reason string) {
		out.Skipped = append(out.Skipped, DBSkip{Name: name, Reason: d.masker.Scrub(reason)})
	}
	pinned, err := d.store.PinnedTemplates(t.Endpoint)
	if err != nil {
		return err
	}
	drop := func(c dbTemplate) error {
		// Asked again under the database's lock: a hydrate may have used it since it was listed.
		unused := func() (bool, error) {
			pins, err := d.store.PinnedTemplates(t.Endpoint)
			if err != nil || pins[c.found.Name] {
				return false, err
			}
			at, ok, err := d.store.Owned(ctx, t.Endpoint, t.Base, c.found.Name, c.found.Identity)
			return ok && !at.After(c.used), err
		}
		busy, err := db.DropDerived(ctx, o, c.found, unused, q.DryRun)
		if errors.Is(err, db.ErrDroppedStillRecorded) {
			out.Removed = append(out.Removed, c.found.Name)
		}
		if err != nil {
			return err
		}
		if busy != "" {
			skip(c.found.Name, busy)
			return nil
		}
		out.Removed = append(out.Removed, c.found.Name)
		return nil
	}
	derived, err := db.ListDerived(ctx, o)
	if err != nil {
		return err
	}
	var templates []dbTemplate
	for _, found := range derived {
		if referenced[found.Name] || pinned[found.Name] {
			continue
		}
		used, ok, err := d.store.Owned(ctx, t.Endpoint, t.Base, found.Name, found.Identity)
		if err != nil {
			return err
		}
		switch {
		case !ok:
			skip(found.Name, "arboveil has no record of creating it")
		case found.Template:
			templates = append(templates, dbTemplate{found, used})
		default:
			if err := drop(dbTemplate{found, used}); err != nil {
				return err
			}
		}
	}
	slices.SortFunc(templates, func(a, b dbTemplate) int { return b.used.Compare(a.used) })
	for i, tpl := range templates {
		if automatic && time.Since(tpl.used) < templateGrace || !automatic && i < q.KeepTemplates {
			continue
		}
		if err := drop(tpl); err != nil {
			return err
		}
	}
	// A spare is only known to be abandoned from this home's record of the daemon that made it.
	spares, err := d.store.WarmSpares(t.Endpoint, t.Base)
	if err != nil {
		return err
	}
	for name, owner := range spares {
		// A spare a lease claimed is that lease's database now.
		if owner == d.dbOwner() || referenced[name] {
			continue
		}
		drops, busy, err := db.SpareState(ctx, o, name)
		if err != nil {
			skip(name, "its sessions cannot be checked: "+err.Error())
			continue
		}
		if busy {
			skip(name, "it has open sessions")
			continue
		}
		if q.DryRun {
			out.Removed = append(out.Removed, drops...)
			continue
		}
		// Run without the spare too: a failed build can leave its shadow behind.
		dropped, err := db.DropSpare(ctx, o, name)
		var left []string
		for _, n := range drops {
			if slices.Contains(dropped, n) {
				out.Removed = append(out.Removed, n)
			} else {
				left = append(left, n)
			}
		}
		if err != nil {
			// With nothing left in place, the unfinished work is the target's record keeping.
			unfinished := t.Base
			if len(left) > 0 {
				unfinished = left[0]
			}
			skip(unfinished, err.Error())
			continue
		}
		if err := d.store.ForgetWarm(ctx, t.Endpoint, name); err != nil {
			return err
		}
	}
	return nil
}
