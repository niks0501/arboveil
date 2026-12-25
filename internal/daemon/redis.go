package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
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
// merged is what its files add up to; each file is also read on top of it, since
// a tool may load one whose values an earlier file hides. The error reports a
// file that could not be read.
func (d *Daemon) mainDatabases(mainRepo string, files []string, merged map[string]string, endpoint string) (map[int]bool, error) {
	used := map[int]bool{}
	_, err := os.Stat(filepath.Join(mainRepo, "artisan"))
	laravel := err == nil
	add := func(view map[string]string) {
		settings := envfile.ReadRedis(view)
		maps.Copy(used, settings.DatabasesOn(endpoint))
		// Laravel caches in database 1 of its own server unless told otherwise.
		if _, set := view["REDIS_CACHE_DB"]; laravel && !set && redisdb.SameServer(settings.Endpoint, endpoint) {
			used[1] = true
		}
	}
	add(merged)
	var unread error
	for _, file := range files {
		own, err := d.readEnv(mainRepo, []string{file})
		if err != nil {
			unread = err
			continue
		}
		view := map[string]string{}
		maps.Copy(view, merged)
		maps.Copy(view, own)
		add(view)
		// Read alone only when it names a server, so none is made up for it.
		if envfile.ReadRedis(own).Identified {
			add(own)
		}
	}
	return used, unread
}

func (d *Daemon) readEnv(root string, files []string) (map[string]string, error) {
	return envfile.LoadTracked(root, files, d.masker, &fileinput.Snapshot{})
}

// reservedDatabases lists what any main checkout uses on endpoint's server, read
// from mainEnv and from every set of env files a lease was made with: projects
// can share one server. The error reports a source it could not read.
func (d *Daemon) reservedDatabases(mainRepo string, files []string, mainEnv map[string]string, endpoint string, records []state.WorktreeRecord) (map[int]bool, error) {
	reserved, unread := d.mainDatabases(mainRepo, files, mainEnv, endpoint)
	seen := map[string]bool{mainRepo + "\x00" + strings.Join(files, "\x00"): true}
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
		used, err := d.mainDatabases(rec.MainRepoPath, src.Files, env, endpoint)
		if err != nil {
			unread = err
		}
		maps.Copy(reserved, used)
	}
	return reserved, unread
}

// redisLease says what this worktree asks of Redis; old is its stored lease.
func (d *Daemon) redisLease(ctx context.Context, wt *gitwt.Info, cfg *config.Config, mainEnv map[string]string, old *state.WorktreeRecord, replaced bool) (state.RedisLease, error) {
	// The main checkout's environment is never rewritten, so it leases nothing.
	if !cfg.Guard.RedisIsolate || wt.IsMain {
		return state.RedisLease{}, nil
	}
	settings := envfile.ReadRedis(mainEnv)
	// Only a loopback server without TLS that the environment names can be asked anything.
	reachable := settings.Identified && !settings.TLS && redisdb.Loopback(settings.Endpoint)
	lease := state.RedisLease{Isolate: true, Endpoint: settings.Endpoint, Mode: cfg.Guard.RedisMode, Cluster: settings.Cluster, Unnumbered: !reachable, Replaced: replaced}
	// No number can be given, so no other project's files need reading.
	if !reachable || lease.Mode == "prefix" || lease.Cluster && lease.Mode != "db" {
		return lease, nil
	}
	// An unreadable source does not block a hydrate; it only stops a new number,
	// and a flush checks again.
	records, unlisted := d.store.ListWorktrees("")
	reserved, unread := d.reservedDatabases(wt.MainRepoPath, cfg.Env.Files, mainEnv, settings.Endpoint, records)
	unread = errors.Join(unlisted, unread)
	// What a running command still writes to is given to nobody else.
	keeps := ""
	if old != nil && !replaced {
		keeps = wt.WorktreePath
	}
	maps.Copy(reserved, d.pinned(settings.Endpoint, keeps, old))
	lease.Reserved = reserved
	target := redisdb.Target{Endpoint: settings.Endpoint, Username: settings.Username, Password: settings.Password}
	// Asked on every provision, since a server offline last time has not answered yet.
	// An "ERR" to SELECT 15 is taken as a Cluster or a server with fewer databases.
	check := lease.Mode == "auto"
	if check {
		target.DB = 15
	}
	assign := old == nil || !lease.Satisfied(*old)
	switch {
	case assign:
		occupied, err := redisdb.Occupied(ctx, target)
		lease.Cluster = lease.Cluster || check && errors.Is(err, redisdb.ErrRefused)
		if err != nil || unread != nil {
			// Another app's keys may be in any database that could not be looked at.
			occupied = map[int]bool{}
			for db := 1; db <= 15; db++ {
				occupied[db] = true
			}
		}
		// What another worktree held when the survey began may have been written
		// and released since it was looked at.
		for _, other := range records {
			if other.RedisDB > 0 && !gitwt.PathEqual(other.WorktreePath, wt.WorktreePath) && redisdb.SameServer(other.RedisEndpoint, settings.Endpoint) {
				occupied[other.RedisDB] = true
			}
		}
		lease.Occupied = occupied
	case check:
		lease.Cluster = errors.Is(redisdb.Probe(ctx, target), redisdb.ErrRefused)
	}
	return lease, nil
}

// execPin is the database a command started by arboveil exec was given.
type execPin struct {
	path, endpoint string
	db             int
}

// ExecLease is the numbered database a command was hydrated with.
type ExecLease struct {
	Worktree, Branch, Endpoint string
	DB                         int
}

// pin holds that database until the returned release runs, and refuses when the
// worktree no longer leases it. The session lock keeps removal and replacement
// out between the check and the hold.
func (d *Daemon) pin(want ExecLease) (release func(), ok bool) {
	path := gitwt.NormalizePath(want.Worktree)
	s := d.session(path)
	s.Lock()
	defer s.Unlock()
	rec, err := d.store.GetWorktree(path)
	// An empty stored branch predates branch tracking.
	if err != nil || rec == nil || rec.RedisDB != want.DB || rec.RedisEndpoint != want.Endpoint || rec.Branch != "" && rec.Branch != want.Branch {
		return nil, false
	}
	p := &execPin{path, rec.RedisEndpoint, rec.RedisDB}
	d.pins.Store(p, true)
	return func() { d.pins.Delete(p) }, true
}

// pinned lists what running commands hold on endpoint's server, leaving out the
// database keeper still leases.
func (d *Daemon) pinned(endpoint, keeper string, kept *state.WorktreeRecord) map[int]bool {
	held := map[int]bool{}
	d.pins.Range(func(k, _ any) bool {
		p := k.(*execPin)
		if redisdb.SameServer(p.endpoint, endpoint) && !(p.path == keeper && kept != nil && p.db == kept.RedisDB) {
			held[p.db] = true
		}
		return true
	})
	return held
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
	records, err := d.store.ListWorktrees("")
	if err != nil {
		return "skipped: cannot read the other leases"
	}
	reserved, err := d.reservedDatabases(wt.MainRepoPath, src.Files, env, wt.RedisEndpoint, records)
	if err != nil || reserved[wt.RedisDB] {
		return "skipped: a main checkout may use this database"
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
