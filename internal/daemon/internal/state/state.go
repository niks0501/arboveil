package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redisdb"
	_ "modernc.org/sqlite"
)

// Store manages arboveil's SQLite WAL state database (~/.arboveil/state.db).
type Store struct {
	db   *sql.DB
	path string
}

// WorktreeRecord stores persistent lease metadata for one hydrated worktree.
type WorktreeRecord struct {
	Source       *CleanupSource `json:"-"`
	WorktreePath string         `json:"worktree_path"`
	MainRepoPath string         `json:"main_repo_path"`
	Project      string         `json:"project"`
	Slug         string         `json:"slug"`
	Branch       string         `json:"branch"`
	Origin       string         `json:"origin"`
	InboxURL     string         `json:"inbox_url"`
	SMTPPort     int            `json:"smtp_port"`
	RedisDB      int            `json:"redis_db"`
	// RedisEndpoint is the host:port that scopes RedisDB; empty on leases older than it.
	RedisEndpoint string `json:"redis_endpoint"`
	RedisMode     string `json:"redis_mode"` // "db", "prefix", or empty without isolation
	WorktreeSlot  int    `json:"worktree_slot"`
	DBMode        string `json:"db_mode"`
	DBName        string `json:"db_name"`
	DBPath        string `json:"db_path"`
	GoldenPath    string `json:"golden_path"`
	HydratedAt    string `json:"hydrated_at"`
	UpdatedAt     string `json:"updated_at"`
}

// ServiceRecord tracks a supervised service inside a worktree.
type ServiceRecord struct {
	WorktreePath string `json:"worktree_path"`
	Name         string `json:"name"`
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	Route        string `json:"route"`
	HMR          bool   `json:"hmr"`
	Origin       string `json:"origin"`
	ReadyURL     string `json:"ready_url"`
	Status       string `json:"status"`
	StartedAt    string `json:"started_at"`
	// Identity is what a later daemon checks before signalling PID.
	Identity string `json:"-"`
}

// Process is a service process an earlier daemon left to be stopped.
type Process struct {
	PID      int
	Identity string
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS worktrees (
	worktree_path TEXT PRIMARY KEY,
	main_repo_path TEXT NOT NULL,
	project TEXT NOT NULL,
	slug TEXT NOT NULL,
	branch TEXT NOT NULL,
	origin TEXT NOT NULL,
	inbox_url TEXT NOT NULL DEFAULT '',
	smtp_port INTEGER NOT NULL DEFAULT 0,
	redis_db INTEGER NOT NULL DEFAULT 1,
	db_mode TEXT NOT NULL DEFAULT 'none',
	db_name TEXT NOT NULL DEFAULT '',
	db_path TEXT NOT NULL DEFAULT '',
	golden_path TEXT NOT NULL DEFAULT '',
	hydrated_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pool_access(name TEXT PRIMARY KEY,last_used INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS pool_links(worktree_path TEXT NOT NULL REFERENCES worktrees(worktree_path) ON DELETE CASCADE,name TEXT NOT NULL,PRIMARY KEY(worktree_path,name));
CREATE TABLE IF NOT EXISTS hydrations(worktree_path TEXT PRIMARY KEY REFERENCES worktrees(worktree_path) ON DELETE CASCADE,stamp TEXT NOT NULL);
-- Kept apart from services, whose rows go whether or not their process could be stopped.
CREATE TABLE IF NOT EXISTS orphans(pid INTEGER NOT NULL,identity TEXT NOT NULL,PRIMARY KEY(pid,identity));
CREATE TABLE IF NOT EXISTS cleanup_sources(worktree_path TEXT PRIMARY KEY REFERENCES worktrees(worktree_path) ON DELETE CASCADE,source TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_worktrees_project_slug ON worktrees(project, slug);

CREATE TABLE IF NOT EXISTS services (
	worktree_path TEXT NOT NULL,
	name TEXT NOT NULL,
	pid INTEGER NOT NULL DEFAULT 0,
	port INTEGER NOT NULL DEFAULT 0,
	route TEXT NOT NULL DEFAULT '',
	hmr INTEGER NOT NULL DEFAULT 0,
	origin TEXT NOT NULL DEFAULT '',
	ready_url TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'stopped',
	started_at TEXT NOT NULL,
	identity TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (worktree_path, name),
	FOREIGN KEY (worktree_path) REFERENCES worktrees(worktree_path) ON DELETE CASCADE
);
`

// Open initializes or opens the SQLite WAL state database under homeDir.
func Open(homeDir string) (*Store, error) {
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		return nil, aperr.Wrap(err, "STATE_DIR_ERROR", fmt.Sprintf("failed to create state directory %s", homeDir), "check directory permissions")
	}
	dbPath := filepath.Join(homeDir, "state.db")
	// Use busy_timeout and WAL journal mode via connection pragmas so concurrent processes wait cleanly.
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, aperr.Wrap(err, "STATE_DB_OPEN_FAILED", fmt.Sprintf("failed to open state database %s", dbPath), "arboveil doctor --json")
	}
	// Single connection per process prevents intra-process lock contention while WAL + busy_timeout coordinates across processes.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=10000; PRAGMA foreign_keys=ON;"); err != nil {
		_ = db.Close()
		return nil, aperr.Wrap(err, "STATE_DB_PRAGMA_FAILED", fmt.Sprintf("failed to configure WAL mode on %s", dbPath), "arboveil doctor --json")
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, aperr.Wrap(err, "STATE_DB_MIGRATE_FAILED", fmt.Sprintf("failed to initialize state schema: %v", err), "arboveil doctor --json")
	}
	if err := addColumns(context.Background(), db, "worktrees", [][2]string{
		{"redis_endpoint", "TEXT NOT NULL DEFAULT ''"},
		{"redis_mode", "TEXT NOT NULL DEFAULT ''"},
		{"worktree_slot", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		_ = db.Close()
		return nil, aperr.Wrap(err, "STATE_DB_MIGRATE_FAILED", fmt.Sprintf("failed to upgrade state schema: %v", err), "arboveil doctor --json")
	}

	// State written before services carried an identity lacks the column.
	var identity int
	err = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('services') WHERE name = 'identity'`).Scan(&identity)
	if err == nil && identity == 0 {
		_, err = db.Exec(`ALTER TABLE services ADD COLUMN identity TEXT NOT NULL DEFAULT ''`)
	}
	if err != nil {
		_ = db.Close()
		return nil, aperr.Wrap(err, "STATE_DB_MIGRATE_FAILED", fmt.Sprintf("failed to initialize state schema: %v", err), "arboveil doctor --json")
	}

	return &Store{db: db, path: dbPath}, nil
}

// Path returns the filesystem path to state.db.
func (s *Store) Path() string {
	return s.path
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// JournalMode returns the active SQLite journal_mode (should be "wal").
func (s *Store) JournalMode() (string, error) {
	var mode string
	err := s.db.QueryRow("PRAGMA journal_mode;").Scan(&mode)
	return mode, err
}

// addColumns adds whichever columns table lacks. The write lock keeps a second
// process from adding one between the read and the ALTER.
func addColumns(ctx context.Context, db *sql.DB, table string, columns [][2]string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	rows, err := conn.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, c := range columns {
		if have[c[0]] {
			continue
		}
		if _, err := conn.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+c[0]+" "+c[1]); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// RedisLease is what a worktree's configuration asks of Redis isolation.
type RedisLease struct {
	Isolate  bool
	Endpoint string
	Mode     string // [guard] redis_mode: "auto" (also when empty), "db" or "prefix"
	// Cluster marks a server with no numbered databases to hand out.
	Cluster bool
	// Reserved holds databases a main checkout uses; none may be leased or flushed.
	Reserved map[int]bool
	// Occupied holds databases not confirmed empty: none is newly assigned, but a
	// worktree keeps the one it already has, whatever is in it.
	Occupied map[int]bool
	// Unnumbered marks a server that is not named, loopback and without TLS.
	Unnumbered bool
	// Replaced marks a path now holding another branch or project: nothing of
	// the stored lease carries over.
	Replaced bool
}

func (l RedisLease) usable(db int) bool {
	return !l.Unnumbered && db >= 1 && db <= 15 && !l.Reserved[db]
}

// Satisfied reports whether rec's stored lease still answers l, so it can stay.
func (l RedisLease) Satisfied(rec WorktreeRecord) bool {
	if !l.Isolate {
		return rec.RedisDB == 0 && rec.RedisMode == ""
	}
	if l.Replaced || rec.RedisEndpoint != l.Endpoint {
		return false
	}
	prefix := rec.RedisMode == "prefix" && rec.RedisDB == 0
	db := rec.RedisMode == "db" && l.usable(rec.RedisDB)
	switch {
	case l.Mode == "prefix":
		return prefix
	case l.Mode == "db":
		return db
	case l.Cluster:
		return prefix
	}
	return prefix || db
}

// UpsertOption changes what UpsertWorktree may rewrite.
type UpsertOption func(*upsertOptions)

type upsertOptions struct{ redis *RedisLease }

// AllocateRedis lets this upsert decide the Redis lease. Without it the stored
// lease is kept, and a new row gets none.
func AllocateRedis(l RedisLease) UpsertOption {
	return func(o *upsertOptions) { o.redis = &l }
}

// UpsertWorktree idempotently registers or updates a worktree lease and gives it
// the lowest free worktree slot.
func (s *Store) UpsertWorktree(ctx context.Context, rec WorktreeRecord, opts ...UpsertOption) (WorktreeRecord, error) {
	var options upsertOptions
	for _, opt := range opts {
		opt(&options)
	}
	rec.WorktreePath = gitwt.NormalizePath(rec.WorktreePath)
	rec.MainRepoPath = gitwt.NormalizePath(rec.MainRepoPath)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return rec, err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return rec, aperr.Wrap(err, "STATE_LOCK_ERROR", "failed to acquire state.db write transaction", "retry command")
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	var old WorktreeRecord
	err = conn.QueryRowContext(ctx,
		`SELECT redis_db, redis_endpoint, redis_mode, worktree_slot, hydrated_at, smtp_port FROM worktrees WHERE worktree_path = ?`,
		rec.WorktreePath,
	).Scan(&old.RedisDB, &old.RedisEndpoint, &old.RedisMode, &old.WorktreeSlot, &old.HydratedAt, &old.SMTPPort)
	exists := err == nil
	if err != nil && err != sql.ErrNoRows {
		return rec, err
	}

	rec.RedisDB, rec.RedisEndpoint, rec.RedisMode = old.RedisDB, old.RedisEndpoint, old.RedisMode
	if l := options.redis; l != nil && !(exists && l.Satisfied(old)) {
		if err := allocateRedis(ctx, conn, &rec, *l); err != nil {
			return rec, err
		}
	}
	if rec.WorktreeSlot = old.WorktreeSlot; rec.WorktreeSlot == 0 {
		used, err := usedNumbers(ctx, conn, `SELECT worktree_slot FROM worktrees`)
		if err != nil {
			return rec, err
		}
		rec.WorktreeSlot = 1
		for used[rec.WorktreeSlot] {
			rec.WorktreeSlot++
		}
	}
	rec.UpdatedAt = now

	if exists {
		if rec.SMTPPort <= 0 {
			rec.SMTPPort = old.SMTPPort
		}
		rec.HydratedAt = old.HydratedAt
		_, err = conn.ExecContext(ctx, `
			UPDATE worktrees SET
				main_repo_path=?, project=?, slug=?, branch=?, origin=?, inbox_url=?,
				smtp_port=?, redis_db=?, redis_endpoint=?, redis_mode=?, worktree_slot=?,
				db_mode=?, db_name=?, db_path=?, golden_path=?, updated_at=?
			WHERE worktree_path=?`,
			rec.MainRepoPath, rec.Project, rec.Slug, rec.Branch, rec.Origin, rec.InboxURL,
			rec.SMTPPort, rec.RedisDB, rec.RedisEndpoint, rec.RedisMode, rec.WorktreeSlot,
			rec.DBMode, rec.DBName, rec.DBPath, rec.GoldenPath, rec.UpdatedAt,
			rec.WorktreePath,
		)
	} else {
		rec.HydratedAt = now
		_, err = conn.ExecContext(ctx, `
			INSERT INTO worktrees (
				worktree_path, main_repo_path, project, slug, branch, origin, inbox_url,
				smtp_port, redis_db, redis_endpoint, redis_mode, worktree_slot,
				db_mode, db_name, db_path, golden_path, hydrated_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec.WorktreePath, rec.MainRepoPath, rec.Project, rec.Slug, rec.Branch, rec.Origin, rec.InboxURL,
			rec.SMTPPort, rec.RedisDB, rec.RedisEndpoint, rec.RedisMode, rec.WorktreeSlot,
			rec.DBMode, rec.DBName, rec.DBPath, rec.GoldenPath, rec.HydratedAt, rec.UpdatedAt,
		)
	}
	if err != nil {
		return rec, err
	}

	if rec.Source != nil {
		b, e := json.Marshal(rec.Source)
		if e != nil {
			return rec, e
		}
		if _, e = conn.ExecContext(ctx, "INSERT OR REPLACE INTO cleanup_sources(worktree_path,source) VALUES (?,?)", rec.WorktreePath, string(b)); e != nil {
			return rec, e
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return rec, err
	}
	committed = true
	return rec, nil
}

// allocateRedis sets rec's Redis lease; rec arrives holding the stored one.
func allocateRedis(ctx context.Context, conn *sql.Conn, rec *WorktreeRecord, l RedisLease) error {
	stored, legacy := rec.RedisDB, rec.RedisMode == ""
	rec.RedisDB, rec.RedisEndpoint, rec.RedisMode = 0, "", ""
	if !l.Isolate {
		return nil
	}
	rec.RedisEndpoint, rec.RedisMode = l.Endpoint, "prefix"
	if l.Mode == "prefix" || l.Cluster && l.Mode != "db" {
		return nil
	}
	held, unknown, err := heldDatabases(ctx, conn, l.Endpoint, rec.WorktreePath)
	if err != nil {
		return err
	}
	// Such a lease was never tied to a server, so its own number is preferred
	// but must pass the same checks as any other.
	if legacy && !l.Replaced && l.usable(stored) && !held[stored] && !unknown[stored] && !l.Occupied[stored] {
		rec.RedisDB, rec.RedisMode = stored, "db"
		return nil
	}
	for i := 1; i <= 15; i++ {
		if l.usable(i) && !held[i] && !unknown[i] && !l.Occupied[i] {
			rec.RedisDB, rec.RedisMode = i, "db"
			return nil
		}
	}
	if l.Mode == "db" {
		return aperr.New("REDIS_SLOTS_EXHAUSTED",
			fmt.Sprintf("no Redis database in 1..15 on %s is confirmed empty and free of other worktrees and main checkouts", l.Endpoint),
			"start Redis, run arboveil clean --json in a finished worktree, or set [guard] redis_mode = \"auto\" in arboveil.toml")
	}
	return nil
}

// heldDatabases lists what other leases hold on endpoint's server, and apart
// from that what leases without an endpoint hold: those could be on any server.
func heldDatabases(ctx context.Context, conn *sql.Conn, endpoint, except string) (held, unknown map[int]bool, err error) {
	rows, err := conn.QueryContext(ctx, `SELECT redis_db, redis_endpoint FROM worktrees WHERE worktree_path != ?`, except)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	held, unknown = map[int]bool{}, map[int]bool{}
	for rows.Next() {
		var n int
		var other string
		if err := rows.Scan(&n, &other); err != nil {
			return nil, nil, err
		}
		if other == "" {
			unknown[n] = true
		} else if redisdb.SameServer(other, endpoint) {
			held[n] = true
		}
	}
	return held, unknown, rows.Err()
}

func usedNumbers(ctx context.Context, conn *sql.Conn, query string, args ...any) (map[int]bool, error) {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[int]bool{}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		used[n] = true
	}
	return used, rows.Err()
}

const worktreeColumns = `worktree_path, main_repo_path, project, slug, branch, origin, inbox_url,
	smtp_port, redis_db, redis_endpoint, redis_mode, worktree_slot,
	db_mode, db_name, db_path, golden_path, hydrated_at, updated_at`

func scanWorktree(row interface{ Scan(...any) error }) (WorktreeRecord, error) {
	var rec WorktreeRecord
	err := row.Scan(
		&rec.WorktreePath, &rec.MainRepoPath, &rec.Project, &rec.Slug, &rec.Branch, &rec.Origin, &rec.InboxURL,
		&rec.SMTPPort, &rec.RedisDB, &rec.RedisEndpoint, &rec.RedisMode, &rec.WorktreeSlot,
		&rec.DBMode, &rec.DBName, &rec.DBPath, &rec.GoldenPath, &rec.HydratedAt, &rec.UpdatedAt,
	)
	return rec, err
}

// GetWorktree returns the record for a worktree path if registered.
func (s *Store) GetWorktree(worktreePath string) (*WorktreeRecord, error) {
	wt := gitwt.NormalizePath(worktreePath)
	rec, err := scanWorktree(s.db.QueryRow(`SELECT `+worktreeColumns+` FROM worktrees WHERE worktree_path = ?`, wt))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListWorktrees returns all registered worktrees, optionally filtered by project.
func (s *Store) ListWorktrees(project string) ([]WorktreeRecord, error) {
	query := `SELECT ` + worktreeColumns + ` FROM worktrees`
	var args []any
	if project != "" {
		query += " WHERE project = ?"
		args = append(args, project)
	}
	query += " ORDER BY hydrated_at ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorktreeRecord
	for rows.Next() {
		rec, err := scanWorktree(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteWorktree removes a worktree and cascades removal of its services.
func (s *Store) DeleteWorktree(worktreePath string) error {
	wt := gitwt.NormalizePath(worktreePath)
	_, err := s.db.Exec(`DELETE FROM worktrees WHERE worktree_path = ?`, wt)
	return err
}

// UpsertService stores or updates a service record for a worktree.
func (s *Store) UpsertService(rec ServiceRecord) error {
	rec.WorktreePath = gitwt.NormalizePath(rec.WorktreePath)
	if rec.StartedAt == "" {
		rec.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	hmrInt := 0
	if rec.HMR {
		hmrInt = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO services (worktree_path, name, pid, port, route, hmr, origin, ready_url, status, started_at, identity)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(worktree_path, name) DO UPDATE SET
			pid=excluded.pid, port=excluded.port, route=excluded.route, hmr=excluded.hmr,
			origin=excluded.origin, ready_url=excluded.ready_url, status=excluded.status, started_at=excluded.started_at, identity=excluded.identity`,
		rec.WorktreePath, rec.Name, rec.PID, rec.Port, rec.Route, hmrInt, rec.Origin, rec.ReadyURL, rec.Status, rec.StartedAt, rec.Identity,
	)
	return err
}

// ListServices returns services registered for a worktree (or all if worktreePath is empty).
func (s *Store) ListServices(worktreePath string) ([]ServiceRecord, error) {
	query := `SELECT worktree_path, name, pid, port, route, hmr, origin, ready_url, status, started_at FROM services`
	var args []any
	if worktreePath != "" {
		query += " WHERE worktree_path = ?"
		args = append(args, gitwt.NormalizePath(worktreePath))
	}
	query += " ORDER BY name ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ServiceRecord
	for rows.Next() {
		var r ServiceRecord
		var hmrInt int
		if err := rows.Scan(&r.WorktreePath, &r.Name, &r.PID, &r.Port, &r.Route, &hmrInt, &r.Origin, &r.ReadyURL, &r.Status, &r.StartedAt); err != nil {
			return nil, err
		}
		r.HMR = hmrInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteServices removes all service records for a worktree.
func (s *Store) DeleteServices(worktreePath string) error {
	_, err := s.db.Exec(`DELETE FROM services WHERE worktree_path = ?`, gitwt.NormalizePath(worktreePath))
	return err
}

// An empty stamp forgets the hydration.
func (s *Store) SetHydrated(worktreePath, stamp string) error {
	path := gitwt.NormalizePath(worktreePath)
	if stamp == "" {
		_, err := s.db.Exec(`DELETE FROM hydrations WHERE worktree_path = ?`, path)
		return err
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO hydrations VALUES (?, ?)`, path, stamp)
	return err
}

func (s *Store) Hydrated(worktreePath string) (string, error) {
	var stamp string
	err := s.db.QueryRow(`SELECT stamp FROM hydrations WHERE worktree_path = ?`, gitwt.NormalizePath(worktreePath)).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return stamp, err
}

// QueueOrphans adds every recorded service process to those still to be stopped
// and returns them all.
func (s *Store) QueueOrphans() ([]Process, error) {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO orphans SELECT pid, identity FROM services WHERE pid > 0 AND identity <> ''`); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT pid, identity FROM orphans`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Process
	for rows.Next() {
		var p Process
		if err := rows.Scan(&p.PID, &p.Identity); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ForgetOrphan drops a process that is stopped or gone.
func (s *Store) ForgetOrphan(p Process) error {
	_, err := s.db.Exec(`DELETE FROM orphans WHERE pid = ? AND identity = ?`, p.PID, p.Identity)
	return err
}

// CleanupSource records how to reload credentials, never the credentials themselves.
type CleanupSource struct {
	StandbySlug               string `json:",omitempty"`
	Files                     []string
	Key, Endpoint, ConfigPath string
	ExplicitDSN               bool
}

func (s *Store) Source(path string) (CleanupSource, error) {
	var src CleanupSource
	var raw string
	e := s.db.QueryRow(`SELECT source FROM cleanup_sources WHERE worktree_path=?`, path).Scan(&raw)
	if e == sql.ErrNoRows {
		return CleanupSource{Files: []string{".env"}, Key: "DB_DATABASE"}, nil
	}
	if e != nil {
		return src, e
	}
	e = json.Unmarshal([]byte(raw), &src)
	return src, e
}

// Keep live pins independently of worktree files, which can disappear before orphan GC.
func (s *Store) TrackPools(path string, names []string) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec(`DELETE FROM pool_links WHERE worktree_path=?`, path); e != nil {
		return e
	}
	for _, name := range names {
		if _, e = tx.Exec(`INSERT OR IGNORE INTO pool_links VALUES(?,?)`, path, name); e != nil {
			return e
		}
		if _, e = tx.Exec(`INSERT OR REPLACE INTO pool_access VALUES(?,?)`, name, time.Now().UnixNano()); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func (s *Store) Pools() (map[string]int64, map[string]bool, error) {
	rows, e := s.db.Query(`SELECT name,last_used,EXISTS(SELECT 1 FROM pool_links l WHERE l.name=a.name) FROM pool_access a`)
	if e != nil {
		return nil, nil, e
	}
	defer rows.Close()
	access := map[string]int64{}
	pins := map[string]bool{}
	for rows.Next() {
		var name string
		var at int64
		var pinned bool
		if e = rows.Scan(&name, &at, &pinned); e != nil {
			return nil, nil, e
		}
		access[name] = at
		pins[name] = pinned
	}
	return access, pins, rows.Err()
}

func (s *Store) ForgetPool(name string) error {
	_, e := s.db.Exec(`DELETE FROM pool_access WHERE name=?`, name)
	return e
}

// Check never initializes a second state writer when doctor runs before daemon startup.
func Check(ctx context.Context, home string) error {
	path := filepath.Join(home, "state.db")
	if _, e := os.Stat(path); os.IsNotExist(e) {
		return nil
	} else if e != nil {
		return e
	}
	db, e := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if e != nil {
		return e
	}
	defer db.Close()
	var mode string
	if e = db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); e != nil {
		return e
	}
	if mode != "wal" {
		return fmt.Errorf("state.db is not in WAL mode")
	}
	return nil
}
