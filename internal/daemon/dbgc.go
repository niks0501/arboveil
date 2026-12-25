package daemon

import (
	"context"
	"encoding/json"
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
	d.RunGC(r.Context())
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

// trackTarget records the server and base a lease derives from. Only server databases leave others behind.
func (d *Daemon) trackTarget(ctx context.Context, o db.Options, src state.CleanupSource, mainRepo string) error {
	if src.Endpoint == "" {
		return nil
	}
	base, err := db.BaseName(o)
	if err != nil || base == "" {
		return err
	}
	return d.store.TrackDBTarget(ctx, state.DBTarget{
		Endpoint: src.Endpoint, Base: base, Mode: o.Config.Mode, Project: o.Project, MainRepoPath: mainRepo,
		Key: src.Key, ConfigPath: src.ConfigPath, Files: src.Files, ExplicitDSN: src.ExplicitDSN,
	})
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
	return o, nil
}

// syncTargets records the targets of leases made before targets were tracked.
func (d *Daemon) syncTargets(ctx context.Context, leases []state.WorktreeRecord) error {
	known, err := d.store.DBTargets()
	if err != nil {
		return err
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
		o := db.Options{Config: cfg, Project: wt.Project, MainRepoRoot: wt.MainRepoPath, MainEnv: env}
		if endpoint, err := db.Endpoint(o); err != nil || endpoint != src.Endpoint {
			continue
		}
		if err := d.trackTarget(ctx, o, src, wt.MainRepoPath); err != nil {
			return err
		}
	}
	return nil
}

type dbTemplate struct {
	name string
	used time.Time
}

func (d *Daemon) collectDatabases(ctx context.Context, q DBGCRequest, automatic bool) (DBGCResult, error) {
	out := DBGCResult{Removed: []string{}, Skipped: []DBSkip{}}
	d.dbGC.Lock()
	defer d.dbGC.Unlock()
	leases, err := d.store.ListWorktrees("")
	if err != nil {
		return out, err
	}
	if err := d.syncTargets(ctx, leases); err != nil {
		return out, err
	}
	targets, err := d.store.DBTargets()
	if err != nil {
		return out, err
	}
	referenced, err := d.store.LeaseTemplates()
	if err != nil {
		return out, err
	}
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
	drop := func(name string) (bool, error) {
		busy, err := db.DropDerived(ctx, o, name, q.DryRun)
		if err != nil {
			return false, err
		}
		if busy != "" {
			out.Skipped = append(out.Skipped, DBSkip{Name: name, Reason: busy})
			return false, nil
		}
		out.Removed = append(out.Removed, name)
		return true, nil
	}
	derived, err := db.ListDerived(ctx, o)
	if err != nil {
		return err
	}
	var templates []dbTemplate
	for _, found := range derived {
		switch {
		case referenced[found.Name]:
		case !found.Template:
			if _, err := drop(found.Name); err != nil {
				return err
			}
		default:
			used, err := d.store.SeeTemplate(ctx, t.Endpoint, found.Name, !q.DryRun)
			if err != nil {
				return err
			}
			templates = append(templates, dbTemplate{found.Name, used})
		}
	}
	slices.SortFunc(templates, func(a, b dbTemplate) int { return b.used.Compare(a.used) })
	for i, tpl := range templates {
		if automatic && time.Since(tpl.used) < templateGrace || !automatic && i < q.KeepTemplates {
			continue
		}
		dropped, err := drop(tpl.name)
		if err != nil {
			return err
		}
		if dropped && !q.DryRun {
			if err := d.store.ForgetTemplate(ctx, t.Endpoint, tpl.name); err != nil {
				return err
			}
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
		found, err := db.Exists(ctx, o, name)
		if err != nil {
			return err
		}
		if found {
			out.Removed = append(out.Removed, name)
		}
		if q.DryRun {
			continue
		}
		if found {
			if err := db.Drop(ctx, o, name, ""); err != nil {
				return err
			}
		}
		if err := d.store.ForgetWarm(ctx, t.Endpoint, name); err != nil {
			return err
		}
	}
	return nil
}
