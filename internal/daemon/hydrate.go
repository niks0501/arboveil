package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/db"
	"github.com/niks0501/arboveil/internal/deps"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/shell"
	"github.com/niks0501/arboveil/internal/supervisor"
)

type Hydration struct {
	Reused            bool                       `json:"reused"`
	Services          []supervisor.ServiceStatus `json:"services"`
	Worktree          *gitwt.Info                `json:"worktree"`
	Config            *config.Config             `json:"-"`
	ConfigPath        string                     `json:"config_path"`
	ProxyPort         int                        `json:"proxy_port"`
	Origin            string                     `json:"origin"`
	InboxURL          string                     `json:"inbox_url"`
	WebhookURL        string                     `json:"webhook_url"`
	SMTPPort          int                        `json:"smtp_port"`
	RedisDB           int                        `json:"redis_db"`
	RedisMode         string                     `json:"redis_mode"`
	RedisEndpoint     string                     `json:"redis_endpoint"`
	WorktreeSlot      int                        `json:"worktree_slot"`
	StoragePath       string                     `json:"storage_path,omitempty"`
	Database          *db.Result                 `json:"database"`
	Deps              *deps.ProvisionResult      `json:"deps"`
	EnvFiles          []*envfile.RewriteResult   `json:"env_files"`
	CopiedFiles       []envfile.CopiedFile       `json:"copied_files"`
	SharedServices    []SharedStatus             `json:"shared_services,omitempty"`
	DurationMS        int64                      `json:"duration_ms"`
	MergedEnv         map[string]string          `json:"merged_env"`
	BrowserProfileDir string                     `json:"browser_profile_dir"`
	// database and checkout identify the database file and the checkout as
	// provisioned.
	database os.FileInfo
	checkout checkoutID
}

func (d *Daemon) provision(ctx context.Context, wt *gitwt.Info, cfg *config.Config, cfgPath string, freshDeps bool, callerEnv []string) (*Hydration, error) {
	return d.provisionTracked(ctx, wt, cfg, cfgPath, freshDeps, callerEnv, &fileinput.Snapshot{})
}

func (d *Daemon) provisionTracked(ctx context.Context, wt *gitwt.Info, cfg *config.Config, cfgPath string, freshDeps bool, callerEnv []string, inputs *fileinput.Snapshot) (*Hydration, error) {

	for _, pair := range callerEnv {
		if k, v, ok := strings.Cut(pair, "="); ok {
			d.masker.AddEnv(k, v)
		}
	}
	// Read main .env early for DB credentials and register any secrets in the masker.
	mainEnv, err := envfile.LoadTracked(wt.MainRepoPath, cfg.Env.Files, d.masker, inputs)
	if err != nil {
		return nil, fmt.Errorf("read main environment: %w", err)
	}
	proxyPort := d.meta.ProxyPort
	// Before anything connects: the Redis lease, the database and hooks may all need them.
	shared, err := d.ensureShared(ctx, wt, cfg, callerEnv, mainEnv)
	if err != nil {
		return nil, err
	}
	rec, err := d.register(ctx, wt, cfg, mainEnv)
	if err != nil {
		return nil, err
	}

	origin, inboxURL := rec.Origin, rec.InboxURL
	webhookURL := proxy.LoopbackWebhookURL(proxyPort, cfg.Project, wt.Slug)

	serviceOrigins := make(map[string]string, len(cfg.Services))
	for name := range cfg.Services {
		serviceOrigins[name] = fmt.Sprintf("http://%s.%s.%s.localhost:%d", name, wt.Slug, cfg.Project, proxyPort)
	}
	depRes, err := d.dependencies(wt, cfg, freshDeps, callerEnv, inputs)
	if err != nil {
		return nil, err
	}
	storagePath := ""
	if cfg.Guard.StorageIsolate {
		storagePath = filepath.Join(wt.WorktreePath, ".arboveil", "storage")
		_ = os.MkdirAll(storagePath, 0o755)
	}
	opts := db.Options{MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath, Project: cfg.Project, Slug: wt.Slug, Config: cfg.Database, MainEnv: mainEnv, CallerEnv: callerEnv}
	var endpoint string
	if !wt.IsMain {
		endpoint, err = db.Endpoint(opts)
		if err != nil {
			return nil, err
		}
		if err := d.own(&opts, cfg.Env.Files, cfgPath); err != nil {
			return nil, err
		}
	}
	var standby string
	claimed := false
	if !wt.IsMain && (cfg.Database.Mode == "mysql" || cfg.Database.Mode == "pg-template") {
		if rec.DBName != "" {
			// Cleanup goes by the recorded server, so changed settings are refused rather than recorded over it.
			if err := d.restoreLease(&opts, *rec); err != nil {
				return nil, err
			}
			if opts.Slug != wt.Slug {
				standby = opts.Slug
			}
		} else if cfg.Database.Mode == "mysql" && cfg.Database.MigrateCmd != "" {
			standby = d.standbys.Claim(&opts)
			if standby != "" {
				opts.Slug = standby
				claimed = true
			}
		}
	}
	plannedName, plannedPath, plannedDBEnv := db.ResolveTarget(opts)
	// Each write gets its own deadline: migrations can outlast the caller.
	saveLease := func() error {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		saved, e := d.store.UpsertWorktree(writeCtx, *rec)
		if e == nil {
			rec = &saved
		}
		return e
	}
	if wt.IsMain {
		// Other projects' leases read these files to stay off this checkout's databases.
		rec.Source = &state.CleanupSource{Files: cfg.Env.Files, Key: cfg.Database.EnvKey}
		if err := saveLease(); err != nil {
			return nil, err
		}
	} else {
		rec.Source = &state.CleanupSource{StandbySlug: standby, Files: cfg.Env.Files, Key: cfg.Database.EnvKey, Endpoint: endpoint, ConfigPath: cfgPath, ExplicitDSN: cfg.Database.DSN != ""}
		// A failed retry with edited settings must not redirect cleanup.
		if rec.DBName == "" && plannedName != "" {
			rec.DBMode, rec.DBName, rec.DBPath = cfg.Database.Mode, plannedName, plannedPath
			if err := saveLease(); err != nil {
				if !claimed {
					return nil, err
				}
				// Only an unrecorded claim still needs rollback. After commit,
				// even an interrupted provision leaves the spare owned by the lease.
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				return nil, errors.Join(err, db.Drop(cleanup, opts, plannedName, plannedPath))
			}
		}
	}
	rctx := envfile.RewriteContext{
		WorktreeSlug:   wt.Slug,
		Origin:         origin,
		ServiceOrigins: serviceOrigins,
		DBDatabase:     plannedDBEnv,
		MainEnv:        mainEnv,
		DBServer:       db.Server(opts),
		MailHost:       "127.0.0.1",
		MailPort:       rec.SMTPPort,
		InboxURL:       inboxURL,
		WebhookURL:     webhookURL,
		RedisDB:        rec.RedisDB,
		RedisEndpoint:  rec.RedisEndpoint,
		RedisMode:      rec.RedisMode,
		WorktreeSlot:   rec.WorktreeSlot,
		StoragePath:    storagePath,
	}
	if !wt.IsMain {
		// A shadow that is not arboveil's is refused before any file names it.
		rctx.Approve = func(values map[string]string) error {
			claim := opts
			claim.WorktreeEnv = values
			return db.ClaimShadow(ctx, claim)
		}
	}
	if !wt.IsMain {
		if err := db.CheckTarget(ctx, opts); err != nil {
			return nil, err
		}
	}
	// Migration commands and hooks may read a copied file, so copy before them.
	copied := []envfile.CopiedFile{}
	if !wt.IsMain {
		files, err := envfile.CopyFiles(ctx, wt.MainRepoPath, wt.WorktreePath, cfg, d.masker)
		if err != nil {
			return nil, aperr.Wrap(err, "COPY_FILES_FAILED", "failed to copy files from the main checkout: "+err.Error(), "check [env] copy_files in arboveil.toml")
		}
		copied = append(copied, files...)
	}
	var envResults []*envfile.RewriteResult
	for _, rel := range cfg.Env.Files {
		if wt.IsMain {
			envResults = append(envResults, &envfile.RewriteResult{
				File:    rel,
				Source:  "skipped (main checkout preserved untouched)",
				Skipped: true,
			})
			continue
		}
		er, err := envfile.IsolateTracked(wt.MainRepoPath, wt.WorktreePath, rel, cfg, rctx, d.masker, inputs)
		if err != nil {
			var refused *aperr.Error
			if errors.As(err, &refused) {
				return nil, err
			}
			return nil, aperr.Wrap(err, "ENV_ISOLATE_FAILED", fmt.Sprintf("failed to isolate %s: %v", rel, err), "check [env] settings in arboveil.toml")
		}
		envResults = append(envResults, er)
	}
	// Migration commands read the on-disk .env, so publish the isolated target before provisioning.
	wtEnv, err := envfile.LoadTracked(wt.WorktreePath, cfg.Env.Files, d.masker, inputs)
	if err != nil {
		return nil, fmt.Errorf("read worktree environment: %w", err)
	}
	opts.WorktreeEnv = wtEnv
	dbRes, err := d.provisionDB(ctx, opts, false)
	if err != nil {
		return nil, err
	}
	if !wt.IsMain {
		rec.DBMode = dbRes.Mode
		rec.DBName = dbRes.DBName
		rec.DBPath = dbRes.DBPath
		rec.GoldenPath = dbRes.GoldenPath

		if err := saveLease(); err != nil {
			return nil, err
		}
		d.standbys.Refill(d.gitContext, opts)
	}
	// Identified before the hooks run, which could replace either. What cannot be
	// identified is never reused.
	database, _ := databaseFile(rec.DBPath)
	checkout := checkoutIdentity(wt)
	overlayEnv(wtEnv, cfg, wt, rec, origin, inboxURL, webhookURL, dbRes.EnvValue, db.Server(opts), callerEnv)

	for _, hook := range cfg.Hooks.PostHydrate {
		if err := shell.RunWithEnv(wt.WorktreePath, hook, wtEnv, callerEnv); err != nil {
			return nil, aperr.Wrap(err, "POST_HYDRATE_HOOK_FAILED", fmt.Sprintf("post_hydrate hook failed (%s): %v", hook, err), hook)
		}
	}

	profile := browserProfile(wt)
	if err = os.MkdirAll(profile, 0700); err != nil {
		return nil, err
	}
	return &Hydration{
		database:      database,
		checkout:      checkout,
		Worktree:      wt,
		Config:        cfg,
		ConfigPath:    cfgPath,
		ProxyPort:     proxyPort,
		Origin:        origin,
		InboxURL:      inboxURL,
		WebhookURL:    webhookURL,
		SMTPPort:      rec.SMTPPort,
		RedisDB:       rec.RedisDB,
		RedisMode:     rec.RedisMode,
		RedisEndpoint: rec.RedisEndpoint,
		WorktreeSlot:  rec.WorktreeSlot,
		StoragePath:   storagePath,
		Database:      dbRes,
		Deps:          depRes,
		EnvFiles:      envResults,
		CopiedFiles:   copied,

		SharedServices:    shared,
		MergedEnv:         wtEnv,
		BrowserProfileDir: profile,
	}, nil
}

// overlayEnv adds what Arboveil derives for a worktree over its env files.
func overlayEnv(env map[string]string, cfg *config.Config, wt *gitwt.Info, rec *state.WorktreeRecord, origin, inboxURL, webhookURL, dbValue, server string, callerEnv []string) {
	env["ORIGIN"] = origin
	env["ARBOVEIL_ORIGIN"] = origin
	env["ARBOVEIL_INBOX_URL"] = inboxURL
	env["ARBOVEIL_WEBHOOK_URL"] = webhookURL
	env["ARBOVEIL_WORKTREE"] = wt.Slug
	env["ARBOVEIL_BROWSER_PROFILE_DIR"] = browserProfile(wt)
	if cfg.Guard.MailSink && rec.SMTPPort > 0 {
		env["MAIL_HOST"] = "127.0.0.1"
		env["MAIL_PORT"] = strconv.Itoa(rec.SMTPPort)
		// A linked worktree's files are already rewritten, and its own [env.rewrite] wins.
		if wt.IsMain {
			for k, v := range envfile.MailValues("127.0.0.1", rec.SMTPPort) {
				if _, ok := env[k]; ok {
					env[k] = v
				}
			}
			maps.Copy(env, envfile.PlainMail(env))
		}
	}
	if cfg.Guard.RedisIsolate && rec.RedisDB > 0 && envfile.LeaseServes(env, rec.RedisEndpoint) {
		env["REDIS_DB"] = strconv.Itoa(rec.RedisDB)
	}
	// No env file may carry the prefix, and it is all that separates this worktree.
	if _, set := env["REDIS_PREFIX"]; !set && !wt.IsMain && cfg.Guard.RedisIsolate && rec.RedisMode == "prefix" {
		env["REDIS_PREFIX"] = envfile.RedisPrefix(wt.Slug)
	}
	if dbValue != "" && cfg.Database.EnvKey != "" {
		if !wt.IsMain {
			// Hooks, services and exec also inherit variables no env file holds.
			maps.Copy(env, envfile.ChildDatabaseVars(db.Inherited(callerEnv, env), server, cfg.Database.EnvKey, cfg.Database.Mode, dbValue))
		} else {
			env[cfg.Database.EnvKey] = dbValue
		}
	}
}

func browserProfile(wt *gitwt.Info) string {
	return filepath.Join(wt.WorktreePath, ".arboveil", "browser-profile")
}

// handleHydratedEnv rebuilds a hydrated worktree's environment without
// installing, migrating or running hooks, and rewrites files only to follow a
// moved mail port. It has its own route so an older daemon refuses the request
// instead of hydrating.
func (d *Daemon) handleHydratedEnv(w http.ResponseWriter, r *http.Request) {
	var req hydrateRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Worktree == nil || req.Config == nil {
		http.Error(w, "invalid hydration", 400)
		return
	}
	s := d.session(req.Worktree.WorktreePath)
	s.Lock()
	defer s.Unlock()
	h, err := d.hydratedEnv(s, req)
	if err == nil {
		err = d.checkShadow(r.Context(), h)
	}
	if err != nil {
		d.failure(w, err)
		return
	}
	if h, err = d.listenMail(s, h); err != nil {
		d.failure(w, err)
		return
	}
	writeJSON(w, 200, h)
}

// completion is a finished hydration as --no-hydrate may reuse it. It holds
// fingerprints of private files, so it lives only in the daemon's memory.
type completion struct {
	h        Hydration
	lease    [8]string
	env      *fileinput.Snapshot
	checkout checkoutID
	database os.FileInfo
}

// databaseFile identifies a worktree's database file: nil when there is none,
// an error when the path is a link or otherwise not a file of its own.
func databaseFile(path string) (os.FileInfo, error) {
	if path == "" {
		return nil, nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file of its own", path)
	}
	// Read through an open handle: on Windows a FileInfo from a path looks its
	// identity up only when compared, by which time the file may be another.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// current reports that the checkout and database hydrated are still in place.
func (c *completion) current(wt *gitwt.Info) bool {
	if !c.checkout.same(checkoutIdentity(wt)) {
		return false
	}
	if c.lease[4] == "" {
		return true
	}
	file, err := databaseFile(c.lease[4])
	if err != nil || file == nil || c.database == nil {
		return false
	}
	return os.SameFile(file, c.database)
}

// checkoutID is the .git that makes a directory this checkout. Its identity
// tells a copy apart. A linked checkout's .git file is never written in use, so
// its size and time also tell apart a new file given the old one's identity.
type checkoutID struct {
	file  os.FileInfo // nil when it could not be identified
	stamp stamp       // zero for the main checkout, whose .git changes with use
}

func checkoutIdentity(wt *gitwt.Info) checkoutID {
	// Read through an open handle, as databaseFile does.
	f, err := os.Open(filepath.Join(wt.WorktreePath, ".git"))
	if err != nil {
		return checkoutID{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return checkoutID{}
	}
	id := checkoutID{file: info}
	if !wt.IsMain {
		id.stamp = stamp{info.Size(), info.ModTime().UnixNano()}
	}
	return id
}

func (c checkoutID) same(now checkoutID) bool {
	return c.file != nil && now.file != nil && c.stamp == now.stamp && os.SameFile(c.file, now.file)
}

func (d *Daemon) lease(path string) ([8]string, error) {
	rec, err := d.store.GetWorktree(path)
	if err != nil || rec == nil {
		return [8]string{}, err
	}
	return [8]string{rec.Project, rec.Slug, rec.DBMode, rec.DBName, rec.DBPath, rec.RedisMode, rec.RedisEndpoint, strconv.Itoa(rec.RedisDB)}, nil
}

// complete keeps the environment exactly as provisioned, with the digests its
// env files had when they were read, so a later change by anyone shows.
func (d *Daemon) complete(h *Hydration, inputs *fileinput.Snapshot) (*completion, error) {
	lease, err := d.lease(h.Worktree.WorktreePath)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, root := range []string{h.Worktree.MainRepoPath, h.Worktree.WorktreePath} {
		for _, f := range h.Config.Env.Files {
			p := filepath.Join(root, f)
			files = append(files, p, p+".example", p+".template")
		}
	}
	kept := Hydration{Worktree: h.Worktree, Config: h.Config, ConfigPath: h.ConfigPath, ProxyPort: h.ProxyPort, Origin: h.Origin, SMTPPort: h.SMTPPort, RedisDB: h.RedisDB, RedisMode: h.RedisMode, RedisEndpoint: h.RedisEndpoint, WorktreeSlot: h.WorktreeSlot, Database: &db.Result{}, MergedEnv: maps.Clone(h.MergedEnv), BrowserProfileDir: h.BrowserProfileDir}
	return &completion{h: kept, lease: lease, env: inputs.Only(files), checkout: h.checkout, database: h.database}, nil
}

func (d *Daemon) hydratedEnv(s *session, req hydrateRequest) (*Hydration, error) {
	done := s.done
	if done != nil && *done.h.Worktree == *req.Worktree && done.h.ConfigPath == req.Path && reflect.DeepEqual(done.h.Config, req.Config) {
		lease, err := d.lease(req.Worktree.WorktreePath)
		if err != nil {
			return nil, err
		}
		// The saved environment was isolated from its caller's database variables, not this one's.
		mode := req.Config.Database.Mode
		sameCaller := mode == "" || mode == "none" || callerDatabaseEnv(req) == s.callerDB
		if sameCaller && lease == done.lease && done.current(req.Worktree) && done.env.Matches() {
			return &done.h, nil
		}
	}
	return nil, aperr.New("NOT_HYDRATED", "this worktree has not been hydrated by the running daemon for its current checkout, settings, env files, database and shell database variables", "arboveil hydrate --json")
}

// retireConsumers stops what still runs against a worktree's current lease.
func (d *Daemon) retireConsumers(wtKey string) error {
	if err := d.standbys.CancelWorktree(wtKey); err != nil {
		return err
	}
	s := d.session(wtKey)
	d.disarm(s)
	s.running = [32]byte{}
	d.proxySrv.ClearServices(wtKey)
	d.sinkMgr.UnbindSMTP(wtKey)
	if err := d.supMgr.StopWorktree(wtKey); err != nil {
		return err
	}
	return d.store.DeleteServices(wtKey)
}

func environment(lists ...[]string) map[string]string {
	out := map[string]string{}
	for _, list := range lists {
		for _, pair := range list {
			if k, v, ok := strings.Cut(pair, "="); ok && k != "" {
				out[k] = v
			}
		}
	}
	return out
}

func (d *Daemon) register(ctx context.Context, wt *gitwt.Info, cfg *config.Config, mainEnv ...map[string]string) (*state.WorktreeRecord, error) {
	wtKey := wt.WorktreePath
	old, err := d.store.GetWorktree(wtKey)
	if err != nil {
		return nil, err
	}
	if old != nil && old.DBName != "" && (old.Project != cfg.Project || config.DatabaseMode(old.DBMode) != cfg.Database.Mode || !gitwt.PathEqual(old.MainRepoPath, wt.MainRepoPath)) {
		return nil, aperr.New("LEASE_CHANGED", "clean the previous database lease before changing repository, project or database mode", "arboveil clean --json")
	}
	// Branch names such as feat/auth and feat-auth normalize to one slug, so the slug alone cannot tell leases apart.
	// An empty stored branch predates branch tracking and is not treated as a switch.
	sameLease := old != nil && old.Slug == wt.Slug && old.Project == cfg.Project && (old.Branch == "" || old.Branch == wt.Branch)
	if old != nil && !sameLease {
		if err := d.retireConsumers(wtKey); err != nil {
			return nil, err
		}
		if _, err := d.drop(ctx, *old); err != nil {
			return nil, aperr.Wrap(err, "LEASE_REPLACE_FAILED", "could not safely retire the old branch database: "+err.Error(), "restore the original database settings and retry hydrate")
		}
	}
	// Hosts are keyed by slug and project; a second checkout with the same pair would silently take over the first one's route.
	peers, err := d.store.ListWorktrees(cfg.Project)
	if err != nil {
		return nil, err
	}
	for _, p := range peers {
		if p.Slug == wt.Slug && !gitwt.PathEqual(p.WorktreePath, wtKey) {
			return nil, aperr.New("SLUG_COLLISION", "another worktree already uses host "+wt.Slug+"."+cfg.Project, "rename the branch or directory of one worktree and retry hydrate")
		}
	}
	var tracked map[string]string
	if len(mainEnv) > 0 {
		tracked = mainEnv[0]
	}
	// A survey is only as good as the leases it saw: another grant slipping in
	// could be used and released again before this one is stored.
	if cfg.Guard.RedisIsolate && !wt.IsMain {
		d.redisGrants.Lock()
		defer d.redisGrants.Unlock()
	}
	lease, err := d.redisLease(ctx, wt, cfg, tracked, old, old != nil && !sameLease)
	if err != nil {
		return nil, err
	}
	smtpPort := 0
	if cfg.Guard.MailSink {
		preferred := 0
		if old != nil {
			preferred = old.SMTPPort
		}
		if smtpPort, err = d.sinkMgr.BindSMTP(wtKey, preferred); err != nil {
			return nil, err
		}
	} else {
		d.sinkMgr.UnbindSMTP(wtKey)
	}

	origin := fmt.Sprintf("http://%s.%s.localhost:%d", wt.Slug, cfg.Project, d.meta.ProxyPort)
	inboxURL := fmt.Sprintf("http://inbox.%s.%s.localhost:%d", wt.Slug, cfg.Project, d.meta.ProxyPort)
	d.proxySrv.RegisterWorktree(wtKey, cfg.Project, wt.Slug)

	if sameLease && old.SMTPPort == smtpPort && old.Origin == origin && old.WorktreeSlot > 0 && lease.Satisfied(*old) {
		return old, nil
	}
	if sameLease {
		// A running service or sleeping preview must not wake onto a database given away.
		if (old.RedisDB > 0 || old.RedisMode != "") && !lease.Satisfied(*old) {
			if err := d.retireConsumers(wtKey); err != nil {
				return nil, err
			}
		}
		old.SMTPPort = smtpPort
		old.Origin = origin
		old.InboxURL = inboxURL
		saved, e := d.store.UpsertWorktree(ctx, *old, state.AllocateRedis(lease))
		return &saved, e
	}
	rec, err := d.store.UpsertWorktree(ctx, state.WorktreeRecord{
		WorktreePath: wtKey,
		MainRepoPath: wt.MainRepoPath,
		Project:      cfg.Project,
		Slug:         wt.Slug,
		Branch:       wt.Branch,
		Origin:       origin,
		InboxURL:     inboxURL,
		SMTPPort:     smtpPort,
		DBMode:       cfg.Database.Mode,
	}, state.AllocateRedis(lease))
	if err != nil {
		// Without a row no clean or collection would ever release these.
		if old == nil {
			d.proxySrv.RemoveWorktree(wtKey)
			d.sinkMgr.RemoveWorktree(wtKey)
		}
		return nil, err
	}

	return &rec, nil
}

// Keep publication and pinning atomic with respect to eviction, not migrations or readiness.
func (d *Daemon) dependencies(wt *gitwt.Info, cfg *config.Config, freshDeps bool, callerEnv []string, inputs *fileinput.Snapshot) (*deps.ProvisionResult, error) {
	d.pools.RLock()
	defer d.pools.RUnlock()
	depRes, err := deps.ProvisionTracked(d.opts.HomeDir, wt.MainRepoPath, wt.WorktreePath, cfg, freshDeps, callerEnv, d.standbys.CancelWorktree, inputs)
	if err != nil {
		return nil, err
	}

	var pools []string
	for _, p := range depRes.Paths {
		if p.PoolPath != "" {
			pools = append(pools, filepath.Base(filepath.Dir(p.PoolPath)))
		}
	}
	if e := d.store.TrackPools(wt.WorktreePath, pools); e != nil {
		return nil, e
	}
	return depRes, nil
}

// checkShadow asks again, before a saved environment is handed out, whether its shadow database is
// still the one arboveil made: Prisma empties it, and it can be replaced after setup.
func (d *Daemon) checkShadow(ctx context.Context, h *Hydration) error {
	wt, cfg := h.Worktree, h.Config
	if wt.IsMain || h.MergedEnv["SHADOW_DATABASE_URL"] == "" {
		return nil
	}
	// An empty caller keeps the daemon's own environment out: the saved one is complete.
	o := db.Options{
		MainRepoRoot: wt.MainRepoPath, WorktreeRoot: wt.WorktreePath, Project: cfg.Project, Slug: wt.Slug, Config: cfg.Database,
		MainEnv: envfile.Load(wt.MainRepoPath, cfg.Env.Files, d.masker), WorktreeEnv: h.MergedEnv, CallerEnv: []string{},
	}
	if src, err := d.store.Source(wt.WorktreePath); err == nil && src.StandbySlug != "" {
		o.Slug = src.StandbySlug
	}
	if err := d.own(&o, cfg.Env.Files, h.ConfigPath); err != nil {
		return err
	}
	return db.ClaimShadow(ctx, o)
}
