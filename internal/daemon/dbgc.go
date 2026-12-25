package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/envfile"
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

// CollectDB removes templates and crashed staging databases nothing refers to, and reports abandoned spares.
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

// dbLedger keeps, for one server and base database, the record of what arboveil created there.
type dbLedger struct {
	d *Daemon
	t state.DBTarget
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
	return l.d.store.RecordOwned(ctx, l.t, name, identity, l.d.dbOwner())
}

func (l dbLedger) Owns(name, identity string) (bool, error) {
	ctx, cancel := l.context()
	defer cancel()
	_, ok, err := l.d.store.Owned(ctx, l.t.Endpoint, l.t.Base, name, identity)
	return ok, err
}

func (l dbLedger) Built(template string) error {
	ctx, cancel := l.context()
	defer cancel()
	if template != "" {
		if err := l.d.store.TouchOwned(ctx, l.t.Endpoint, template); err != nil {
			return err
		}
	}
	rec, err := l.d.store.GetWorktree(l.worktree)
	if err != nil || rec == nil {
		return err
	}
	return l.d.store.PinTemplate(ctx, l.worktree, l.t.Endpoint, template)
}

func (l dbLedger) Forget(name string) error {
	ctx, cancel := l.context()
	defer cancel()
	return l.d.store.ForgetOwned(ctx, l.t.Endpoint, name)
}

// own gives o the inventory of its server, with what it takes to reach that server again once every
// worktree that used it is gone. files and cfgPath say where those settings are read.
func (d *Daemon) own(o *db.Options, files []string, cfgPath string) error {
	endpoint, err := db.Endpoint(*o)
	if err != nil || endpoint == "" {
		return err
	}
	base, err := db.BaseName(*o)
	if err != nil {
		return err
	}
	o.Ledger = dbLedger{d, state.DBTarget{
		Endpoint: endpoint, Base: base, Mode: o.Config.Mode, Project: o.Project, MainRepoPath: o.MainRepoRoot,
		Key: o.Config.EnvKey, ConfigPath: cfgPath, Files: files, ExplicitDSN: o.Config.DSN != "",
	}, o.WorktreeRoot}
	return nil
}

// recordedOptions rebuilds the connection a database was made through from the main checkout's
// settings as they read now, and refuses settings that are gone. worktree is where an explicit DSN's
// configuration is read.
func (d *Daemon) recordedOptions(t state.DBTarget, worktree string) (db.Options, string, error) {
	cfg := config.DatabaseConfig{Mode: t.Mode, EnvKey: t.Key}
	if t.ExplicitDSN {
		c, _, err := config.Load(worktree, t.MainRepoPath, t.ConfigPath)
		if err != nil {
			return db.Options{}, "", err
		}
		cfg.DSN = c.Database.DSN
	}
	env := envfile.Load(t.MainRepoPath, t.Files, d.masker)
	o := db.Options{Config: cfg, Project: t.Project, MainRepoRoot: t.MainRepoPath, WorktreeRoot: worktree, MainEnv: env}
	endpoint, err := db.Endpoint(o)
	if err == nil && endpoint != "" && len(env) == 0 && cfg.DSN == "" {
		err = fmt.Errorf("its connection settings are gone")
	}
	return o, endpoint, err
}

// targetOptions is recordedOptions for a target, refusing settings that now name another server or
// database.
func (d *Daemon) targetOptions(t state.DBTarget) (db.Options, error) {
	o, endpoint, err := d.recordedOptions(t, t.MainRepoPath)
	if err != nil {
		return o, err
	}
	base, err := db.BaseName(o)
	if err != nil {
		return o, err
	}
	if endpoint != t.Endpoint || base != t.Base {
		return o, fmt.Errorf("its connection settings no longer name the recorded server and database")
	}
	return o, d.own(&o, t.Files, t.ConfigPath)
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
	targets, err := d.store.DBTargets()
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
	// A spare a stopped daemon left is reported and never dropped.
	// A spare a lease claimed is that lease's database now.
	held, err := d.store.HeldElsewhere(t.Endpoint, t.Base, d.dbOwner())
	if err != nil || config.DatabaseMode(t.Mode) != "mysql" {
		return err
	}
	for _, name := range held {
		if referenced[name] || !strings.Contains(name, "_av_warm_") {
			continue
		}
		found, err := db.Present(ctx, o, name)
		switch {
		case err != nil:
			skip(name, err.Error())
		case found:
			skip(name, "a MySQL spare a stopped daemon left is not removed; drop it yourself if it is unused")
		case !q.DryRun:
			if err := d.store.ForgetOwned(ctx, t.Endpoint, name); err != nil {
				return err
			}
		}
	}
	return nil
}
