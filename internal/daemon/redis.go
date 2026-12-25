package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redisdb"
)

// mainDatabases lists the Redis databases one main checkout uses.
func mainDatabases(mainRepo string, env map[string]string) map[int]bool {
	used := envfile.ReadRedis(env).Databases
	// Laravel caches in database 1 unless told otherwise.
	if _, set := env["REDIS_CACHE_DB"]; !set {
		if _, err := os.Stat(filepath.Join(mainRepo, "artisan")); err == nil {
			used[1] = true
		}
	}
	return used
}

// reservedDatabases adds every other registered main checkout's databases to
// mainRepo's own: projects can share one server.
func (d *Daemon) reservedDatabases(mainRepo string, env map[string]string) (map[int]bool, error) {
	reserved := mainDatabases(mainRepo, env)
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{mainRepo: true}
	for _, rec := range records {
		if seen[rec.MainRepoPath] {
			continue
		}
		seen[rec.MainRepoPath] = true
		src, err := d.store.Source(rec.WorktreePath)
		if err != nil {
			return nil, err
		}
		for db := range mainDatabases(rec.MainRepoPath, envfile.Load(rec.MainRepoPath, src.Files, d.masker)) {
			reserved[db] = true
		}
	}
	return reserved, nil
}

// redisLease says what this worktree asks of Redis; old is its stored lease.
func (d *Daemon) redisLease(ctx context.Context, wt *gitwt.Info, cfg *config.Config, mainEnv map[string]string, old *state.WorktreeRecord) (state.RedisLease, error) {
	// The main checkout's environment is never rewritten, so it leases nothing.
	if !cfg.Guard.RedisIsolate || wt.IsMain {
		return state.RedisLease{}, nil
	}
	settings := envfile.ReadRedis(mainEnv)
	reserved, err := d.reservedDatabases(wt.MainRepoPath, mainEnv)
	if err != nil {
		return state.RedisLease{}, err
	}
	lease := state.RedisLease{Isolate: true, Endpoint: settings.Endpoint, Mode: cfg.Guard.RedisMode, Cluster: settings.Cluster, Reserved: reserved}
	if lease.Mode == "auto" && !lease.Cluster && settings.Present && !settings.TLS && redisdb.Loopback(settings.Endpoint) && (old == nil || !lease.Satisfied(*old)) {
		// Only a Cluster or a server with under 16 databases refuses 15; an offline server is leased as usual.
		err := redisdb.Probe(ctx, redisdb.Target{Endpoint: settings.Endpoint, Username: settings.Username, Password: settings.Password, DB: 15})
		lease.Cluster = errors.Is(err, redisdb.ErrRefused)
	}
	return lease, nil
}

// flushRedis empties the database wt leased and says what happened; empty means
// wt held none. It never fails a clean: an offline server is only reported.
func (d *Daemon) flushRedis(ctx context.Context, wt state.WorktreeRecord) string {
	if wt.RedisMode == "prefix" {
		return "skipped: keys under " + envfile.RedisPrefix(wt.Slug) + " in the shared database are kept"
	}
	if wt.RedisMode != "db" || wt.RedisDB < 1 || gitwt.PathEqual(wt.WorktreePath, wt.MainRepoPath) {
		return ""
	}
	src, err := d.store.Source(wt.WorktreePath)
	if err != nil {
		return "skipped: cannot read the lease source"
	}
	env := envfile.Load(wt.MainRepoPath, src.Files, d.masker)
	settings := envfile.ReadRedis(env)
	switch {
	// Without a Redis setting the server on the default port is not known to be this project's.
	case !settings.Present:
		return "skipped: the main environment names no Redis server"
	case settings.Endpoint != wt.RedisEndpoint:
		return "skipped: the Redis server changed since hydrate"
	case settings.TLS:
		return "skipped: TLS is not supported"
	case !redisdb.Loopback(wt.RedisEndpoint):
		return "skipped: the Redis server is not loopback"
	}
	reserved, err := d.reservedDatabases(wt.MainRepoPath, env)
	if err != nil || reserved[wt.RedisDB] {
		return "skipped: a main checkout may use this database"
	}
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return "skipped: cannot read the other leases"
	}
	for _, other := range records {
		if other.WorktreePath != wt.WorktreePath && other.RedisDB == wt.RedisDB && (other.RedisEndpoint == wt.RedisEndpoint || other.RedisEndpoint == "") {
			return "skipped: another worktree holds this database"
		}
	}
	if err := redisdb.Flush(ctx, redisdb.Target{Endpoint: wt.RedisEndpoint, Username: settings.Username, Password: settings.Password, DB: wt.RedisDB}); err != nil {
		return "failed: " + d.masker.Scrub(err.Error())
	}
	return "flushed"
}

func (d *Daemon) handleRedisFlush(w http.ResponseWriter, r *http.Request) {
	var req worktreeOnlyReq
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "invalid flush", 400)
		return
	}
	path := gitwt.NormalizePath(req.WorktreePath)
	s := d.session(path)
	s.Lock()
	defer s.Unlock()
	rec, err := d.store.GetWorktree(path)
	if err != nil {
		d.failure(w, err)
		return
	}
	var out redisFlushResult
	if rec != nil {
		out.Status = d.flushRedis(r.Context(), *rec)
	}
	writeJSON(w, 200, out)
}

type redisFlushResult struct{ Status string }

// FlushRedis empties the database leased to the worktree at path.
func FlushRedis(ctx context.Context, home string, port int, path string) (string, error) {
	var out redisFlushResult
	err := request(ctx, home, port, "/redis/flush", worktreeOnlyReq{WorktreePath: path}, &out)
	return out.Status, err
}
