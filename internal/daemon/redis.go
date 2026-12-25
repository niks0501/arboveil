package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/daemon/internal/state"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redisdb"
)

// mainDatabases lists the databases one main checkout uses on endpoint's server.
func mainDatabases(mainRepo string, env map[string]string, endpoint string) map[int]bool {
	used := envfile.ReadRedis(env).DatabasesOn(endpoint)
	// Laravel caches in database 1 unless told otherwise.
	if _, set := env["REDIS_CACHE_DB"]; !set {
		if _, err := os.Stat(filepath.Join(mainRepo, "artisan")); err == nil {
			used[1] = true
		}
	}
	return used
}

func (d *Daemon) readEnv(root string, files []string) (map[string]string, error) {
	return envfile.LoadTracked(root, files, d.masker, &fileinput.Snapshot{})
}

// reservedDatabases lists what any main checkout uses on endpoint's server, read
// from mainEnv and from every set of env files a lease was made with: projects
// can share one server. The error reports a source it could not read.
func (d *Daemon) reservedDatabases(mainRepo string, mainEnv map[string]string, endpoint string) (map[int]bool, error) {
	reserved := mainDatabases(mainRepo, mainEnv, endpoint)
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return reserved, err
	}
	var unread error
	seen := map[string]bool{}
	for _, rec := range records {
		src, err := d.store.Source(rec.WorktreePath)
		if err != nil {
			unread = err
			continue
		}
		key := rec.MainRepoPath + "\x00" + strings.Join(src.Files, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		env, err := d.readEnv(rec.MainRepoPath, src.Files)
		if err != nil {
			unread = err
			continue
		}
		for db := range mainDatabases(rec.MainRepoPath, env, endpoint) {
			reserved[db] = true
		}
	}
	return reserved, unread
}

// redisLease says what this worktree asks of Redis; old is its stored lease.
func (d *Daemon) redisLease(ctx context.Context, wt *gitwt.Info, cfg *config.Config, mainEnv map[string]string, old *state.WorktreeRecord) (state.RedisLease, error) {
	// The main checkout's environment is never rewritten, so it leases nothing.
	if !cfg.Guard.RedisIsolate || wt.IsMain {
		return state.RedisLease{}, nil
	}
	settings := envfile.ReadRedis(mainEnv)
	// An unreadable source does not block a hydrate; a flush checks again and skips.
	reserved, _ := d.reservedDatabases(wt.MainRepoPath, mainEnv, settings.Endpoint)
	lease := state.RedisLease{Isolate: true, Endpoint: settings.Endpoint, Mode: cfg.Guard.RedisMode, Cluster: settings.Cluster, Reserved: reserved}
	// Only a loopback server without TLS that the environment names can be asked anything.
	reachable := settings.Identified && !settings.TLS && redisdb.Loopback(settings.Endpoint)
	target := redisdb.Target{Endpoint: settings.Endpoint, Username: settings.Username, Password: settings.Password, DB: 15}
	if lease.Mode == "auto" && !lease.Cluster && reachable {
		// Asked on every provision, since a server offline last time has not answered yet.
		// An "ERR" to SELECT 15 is taken as a Cluster or a server with fewer databases.
		lease.Cluster = errors.Is(redisdb.Probe(ctx, target), redisdb.ErrRefused)
	}
	if lease.Mode == "prefix" || old != nil && lease.Satisfied(*old) {
		return lease, nil
	}
	var occupied map[int]bool
	var err error
	if reachable {
		occupied, err = redisdb.Occupied(ctx, target)
	}
	if !reachable || err != nil {
		// Another app's keys may be in any database that could not be looked at.
		occupied = map[int]bool{}
		for db := 1; db <= 15; db++ {
			occupied[db] = true
		}
	}
	lease.Occupied = occupied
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
	env, err := d.readEnv(wt.MainRepoPath, src.Files)
	if err != nil {
		return "skipped: cannot read the main environment"
	}
	settings := envfile.ReadRedis(env)
	switch {
	// Without a Redis setting the server on the default port is not known to be this project's.
	case !settings.Identified:
		return "skipped: the main environment names no Redis server"
	case settings.Endpoint != wt.RedisEndpoint:
		return "skipped: the Redis server changed since hydrate"
	case settings.TLS:
		return "skipped: TLS is not supported"
	case !redisdb.Loopback(wt.RedisEndpoint):
		return "skipped: the Redis server is not loopback"
	}
	reserved, err := d.reservedDatabases(wt.MainRepoPath, env, wt.RedisEndpoint)
	if err != nil || reserved[wt.RedisDB] {
		return "skipped: a main checkout may use this database"
	}
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return "skipped: cannot read the other leases"
	}
	for _, other := range records {
		if other.WorktreePath != wt.WorktreePath && other.RedisDB == wt.RedisDB && (other.RedisEndpoint == "" || redisdb.SameServer(other.RedisEndpoint, wt.RedisEndpoint)) {
			return "skipped: another worktree holds this database"
		}
	}
	if err := redisdb.Flush(ctx, redisdb.Target{Endpoint: wt.RedisEndpoint, Username: settings.Username, Password: settings.Password, DB: wt.RedisDB}); err != nil {
		return "failed: " + d.masker.Scrub(err.Error())
	}
	return "flushed"
}

// A reset runs outside the daemon, so it names the lease before it starts and
// only that lease, unchanged, is flushed afterwards.
type redisFlushRequest struct{ WorktreePath, Branch, Generation string }

type redisFlushResult struct{ Status, Generation string }

func (d *Daemon) handleRedisFlush(w http.ResponseWriter, r *http.Request) {
	var req redisFlushRequest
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
	switch {
	case rec == nil:
	case rec.Branch != "" && rec.Branch != req.Branch || req.Generation != "" && req.Generation != rec.UpdatedAt:
		out.Status = "skipped: the lease changed during the reset"
	case req.Generation == "":
		out.Generation = rec.UpdatedAt
	default:
		out.Status = d.flushRedis(r.Context(), *rec)
	}
	writeJSON(w, 200, out)
}

// RedisLeaseGeneration names the worktree's lease for a later FlushRedis; empty
// means there is nothing of branch's to flush, and status then says why if it should.
func RedisLeaseGeneration(ctx context.Context, home string, port int, path, branch string) (generation, status string, err error) {
	var out redisFlushResult
	err = request(ctx, home, port, "/redis/flush", redisFlushRequest{WorktreePath: path, Branch: branch}, &out)
	return out.Generation, out.Status, err
}

// FlushRedis empties the database of the lease generation names.
func FlushRedis(ctx context.Context, home string, port int, path, branch, generation string) (string, error) {
	var out redisFlushResult
	err := request(ctx, home, port, "/redis/flush", redisFlushRequest{path, branch, generation}, &out)
	return out.Status, err
}
