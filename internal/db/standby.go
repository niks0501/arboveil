package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// One spare per project. Claims transfer the actual database name, not its
// tables: MySQL cannot atomically rename databases with views and triggers.
type Standbys struct {
	mu       sync.Mutex
	projects map[project]*slot
	workers  sync.WaitGroup
	active   map[*slot]struct{}
	closed   bool
	// unstopped keeps, by worktree, the migrations that could not be stopped.
	unstopped map[string][]*supervisor.StillRunning
}
type project struct{ root, name string }
type slot struct {
	root   string
	cancel context.CancelFunc
	done   chan struct{}
	hash   [32]byte
	ready  *spare
}
type spare struct {
	opts Options
	name string
}

func schemaHash(o Options) ([32]byte, error) {
	var key [32]byte
	dsn, base, e := mysqlAdminDSN(o)
	if e != nil {
		return key, e
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q %q", dsn, base, o.Config.EnvKey, o.Config.MigrateCmd)
	// Migration sources belong to the requesting branch, not the main checkout.
	sources := []string{"database/migrations", "database/seeders", "database/schema", "migrations", "prisma", "drizzle", "schema.sql"}
	for _, arg := range strings.Fields(o.Config.MigrateCmd) {
		path := strings.Trim(arg, `"'`)
		if filepath.IsLocal(path) && filepath.Ext(path) != "" && !strings.HasPrefix(path, "-") {
			if info, e := os.Lstat(filepath.Join(o.WorktreeRoot, path)); e == nil && !info.IsDir() {
				sources = append(sources, path)
			}
		}
	}
	for _, dir := range sources {
		root := filepath.Join(o.WorktreeRoot, dir)
		e = filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
			if path == root && os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("unsupported migration source")
			}
			rel, e := filepath.Rel(o.WorktreeRoot, path)
			if e != nil {
				return e
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			fmt.Fprintf(h, "%q:%x", rel, sha256.Sum256(b))
			return nil
		})
		if e != nil {
			return key, e
		}
	}
	copy(key[:], h.Sum(nil))
	return key, nil
}

// Claim never waits for a migration. An empty or outdated slot uses the normal
// foreground provisioner; Refill starts only after the environment is isolated.
func (p *Standbys) Claim(opts *Options) string {
	o := *opts
	hash, e := schemaHash(o)
	if e != nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.projects[project{o.MainRepoRoot, o.Project}]
	if s == nil || s.hash != hash || s.ready == nil {
		return ""
	}
	opts.claimed = true
	slug := s.ready.opts.Slug
	s.ready = nil
	delete(p.projects, project{o.MainRepoRoot, o.Project})
	return slug
}

func (p *Standbys) Refill(ctx context.Context, o Options) {
	if o.Config.Mode != "mysql" || strings.TrimSpace(o.Config.MigrateCmd) == "" {
		return
	}
	key := project{o.MainRepoRoot, o.Project}
	hash, e := schemaHash(o)
	if e != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if p.projects == nil {
		p.projects = make(map[project]*slot)
		p.active = make(map[*slot]struct{})
	}
	old := p.projects[key]
	if old != nil && old.hash == hash {
		return
	}
	o.WorktreeEnv = maps.Clone(o.WorktreeEnv)
	if old != nil {
		old.cancel()
	}
	build, cancel := context.WithTimeout(ctx, 10*time.Minute)
	s := &slot{hash: hash, root: o.WorktreeRoot, cancel: cancel, done: make(chan struct{})}
	p.active[s] = struct{}{}
	p.projects[key] = s
	p.workers.Go(func() {
		defer func() {
			cancel()
			p.mu.Lock()
			delete(p.active, s)
			close(s.done)
			p.mu.Unlock()
		}()
		if old != nil && old.ready != nil {
			old.ready.drop()
		}
		var id [12]byte
		rand.Read(id[:])
		o.Slug = "warm_" + hex.EncodeToString(id[:])
		o.standby = true
		res, err := provisionMySQL(build, o, false)
		var running *supervisor.StillRunning
		if errors.As(err, &running) {
			p.mu.Lock()
			if p.unstopped == nil {
				p.unstopped = make(map[string][]*supervisor.StillRunning)
			}
			p.unstopped[s.root] = append(p.unstopped[s.root], running)
			p.mu.Unlock()
		}
		var db *spare
		if err == nil {
			o.WorktreeEnv = nil
			o.CallerEnv = nil
			db = &spare{opts: o, name: res.DBName}
		}
		final, e := schemaHash(o)
		p.mu.Lock()
		if p.projects[key] == s {
			if err == nil && e == nil && hash == final && build.Err() == nil {
				s.ready = db
				db = nil
			} else {
				delete(p.projects, key)
			}
		}
		p.mu.Unlock()
		if db != nil {
			db.drop()
		}
	})
}

// A replacement may already own the project slot while an older migration
// still holds files. Drain both before the daemon unlinks the checkout, and
// leave the checkout alone on error: a migration may still run in it.
func (p *Standbys) CancelWorktree(root string) error {
	p.mu.Lock()
	var wait []chan struct{}
	for s := range p.active {
		if s.root == root {
			s.cancel()
			wait = append(wait, s.done)
		}
	}
	p.mu.Unlock()
	for _, done := range wait {
		<-done
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopLeft(root)
}

// stopLeft tries again on the migrations of root that could not be stopped. The
// caller holds mu.
func (p *Standbys) stopLeft(root string) error {
	if len(p.unstopped[root]) == 0 {
		return nil
	}
	var errs []error
	p.unstopped[root] = slices.DeleteFunc(p.unstopped[root], func(r *supervisor.StillRunning) bool {
		err := r.Stop()
		if err != nil {
			errs = append(errs, fmt.Errorf("%v: %w", r, err))
		}
		return err == nil
	})
	if len(p.unstopped[root]) == 0 {
		delete(p.unstopped, root)
	}
	return errors.Join(errs...)
}

func (s *spare) drop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = Drop(ctx, s.opts, s.name, "")
}

func (p *Standbys) Close() {
	p.mu.Lock()
	p.closed = true
	for s := range p.active {
		s.cancel()
	}
	slots := p.projects
	p.projects = nil
	p.mu.Unlock()
	p.workers.Wait()
	p.mu.Lock()
	for root := range p.unstopped {
		if err := p.stopLeft(root); err != nil {
			log.Printf("arboveil: %v", err)
		}
	}
	p.mu.Unlock()
	for _, s := range slots {
		if s.ready != nil {
			s.ready.drop()
		}
	}
}

func migrateMySQL(ctx context.Context, o Options, name string) error {
	if !o.standby {
		return runMigrateCmd(o.WorktreeRoot, o.Config.MigrateCmd, o.Config.EnvKey, name, o.WorktreeEnv, o.CallerEnv)
	}
	if o.CallerEnv == nil {
		o.CallerEnv = os.Environ()
	}
	var env []string
	for k, v := range migrateEnv(o.Config.EnvKey, name, o.WorktreeEnv, o.CallerEnv) {
		env = append(env, k+"="+v)
	}
	return supervisor.RunBackground(ctx, o.Config.MigrateCmd, o.WorktreeRoot, env)
}

// WaitForRefill waits for the current build without claiming its result.
// Foreground provisioning must use the nonblocking Claim instead.
func (p *Standbys) WaitForRefill(root, name string) string {
	key := project{root, name}
	p.mu.Lock()
	s := p.projects[key]
	p.mu.Unlock()
	if s == nil {
		return ""
	}
	<-s.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.projects[key] != s || s.ready == nil {
		return ""
	}
	return s.ready.name
}
