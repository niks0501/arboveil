package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/shell"
	"github.com/niks0501/arboveil/internal/supervisor"
	"modernc.org/sqlite"
)

// Ledger is the record of the databases arboveil created on a server. Identity is the server's own
// identifier where it has one, so a database recreated under the same name is not mistaken for ours.
type Ledger interface {
	Created(name, identity string) error
	Owns(name, identity string) (bool, error)
	// Built records what the worktree's database was just made from: a template, or nothing.
	Built(template string) error
	Forget(name string) error
}

func (o Options) owns(name, identity string) (bool, error) {
	if o.Ledger == nil {
		return false, nil
	}
	return o.Ledger.Owns(name, identity)
}

func (o Options) kept(name string) {
	if o.Kept != nil {
		o.Kept(name)
	}
}

func (o Options) created(name, identity string) error {
	if o.Ledger == nil {
		return nil
	}
	return o.Ledger.Created(name, identity)
}

func shadowTaken(name string) error {
	return taken("SHADOW_DB_NOT_OWNED", name)
}

func taken(code aperr.Code, name string) error {
	return aperr.New(code,
		fmt.Sprintf("database %s already exists and arboveil has no record of creating it", name),
		"rename or drop that database yourself, then run the command again")
}

// Options configures database provisioning, reset, or teardown for one worktree.
type Options struct {
	// onCreate runs once a new MySQL database exists and before anything else uses it.
	onCreate         func(name, identity string) error
	standby, claimed bool
	CallerEnv        []string
	MainRepoRoot     string
	WorktreeRoot     string
	Project          string
	Slug             string
	Config           config.DatabaseConfig
	MainEnv          map[string]string
	WorktreeEnv      map[string]string
	// Ledger proves which databases arboveil created. Without one nothing is taken to be its own.
	Ledger Ledger
	// Kept, when set, is told each database a drop left because arboveil cannot show it made it.
	Kept func(name string)
}

// Result describes the isolated database provisioned for a worktree.
type Result struct {
	Warm       bool   `json:"warm,omitempty"`
	Mode       string `json:"mode"`
	DBName     string `json:"db_name"`
	DBPath     string `json:"db_path,omitempty"`
	GoldenPath string `json:"golden_path,omitempty"`
	TemplateDB string `json:"template_db,omitempty"`
	EnvValue   string `json:"env_value"`
	DurationMS int64  `json:"duration_ms"`
	Reset      bool   `json:"reset,omitempty"`
}

var validIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
var nonIdentCharRe = regexp.MustCompile(`[^a-z0-9_]+`)

// SanitizeDBName produces a safe SQL database identifier (<=63 chars) derived from base + worktree slug,
// always preserving the "_av_" ownership marker so Drop() never refuses to clean it up.
func SanitizeDBName(base, slug string) string {
	b := nonIdentCharRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(base)), "_")
	b = strings.Trim(b, "_")
	if b == "" {
		b = "app"
	}
	s := nonIdentCharRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(slug)), "_")
	s = strings.Trim(s, "_")
	if s == "" {
		s = "wt"
	}
	if b[0] >= '0' && b[0] <= '9' {
		b = "db_" + b
	}
	const marker = "_av_"
	combined := b + marker + s
	if len(combined) > 63 {
		h := sha256.Sum256([]byte(combined))
		hashSuffix := hex.EncodeToString(h[:4]) // 8 chars
		if len(b) > 20 {
			b = strings.TrimRight(b[:20], "_")
		}
		// Reserve len(b) + len(marker) + 1 ("_") + len(hashSuffix)
		maxSlug := 63 - len(b) - len(marker) - 1 - len(hashSuffix)
		if maxSlug < 4 {
			maxSlug = 4
		}
		if len(s) > maxSlug {
			s = strings.TrimRight(s[:maxSlug], "_")
		}
		combined = b + marker + s + "_" + hashSuffix
	}
	return combined
}

func assertValidIdent(name string) error {
	if !validIdentRe.MatchString(name) {
		return aperr.New("DB_INVALID_IDENTIFIER",
			fmt.Sprintf("invalid database identifier %q", name),
			"use alphanumeric and underscore characters in project/branch names")
	}
	return nil
}

// ResolveTarget computes the deterministic database identifier and env value for a worktree before provisioning.
func ResolveTarget(opts Options) (dbName, dbPath, envValue string) {
	mode := opts.Config.Mode
	if mode == "" || mode == "none" {
		return "", "", ""
	}
	if gitwt.PathEqual(opts.MainRepoRoot, opts.WorktreeRoot) {
		v := opts.MainEnv[opts.Config.EnvKey]
		return v, "", v
	}
	switch mode {
	case "sqlite-backup":
		dest := sqliteDestPath(opts.WorktreeRoot, opts.Slug)
		return filepath.Base(dest), dest, dest
	case "pg-template":
		_, baseDB, err := postgresAdminDSN(opts)
		if err != nil || baseDB == "" {
			baseDB = opts.Project
		}
		wtDB := SanitizeDBName(baseDB, opts.Slug)
		return wtDB, "", wtDB
	case "mysql", "mysql-pool", "mysql-schema":
		_, baseDB, err := mysqlAdminDSN(opts)
		if err != nil || baseDB == "" {
			baseDB = opts.Project
		}
		wtDB := SanitizeDBName(baseDB, opts.Slug)
		return wtDB, "", wtDB
	default:
		return "", "", ""
	}
}

// Provision creates or reuses an isolated database clone for a worktree.
func Provision(ctx context.Context, opts Options, forceReset bool) (*Result, error) {
	start := time.Now()
	mode := opts.Config.Mode
	if mode == "" || mode == "none" {
		return &Result{Mode: "none"}, nil
	}
	if gitwt.PathEqual(opts.MainRepoRoot, opts.WorktreeRoot) && !forceReset {
		// Do not clobber the main repository's primary database during main-repo hydration.
		return &Result{
			Mode:     mode,
			DBName:   opts.MainEnv[opts.Config.EnvKey],
			EnvValue: opts.MainEnv[opts.Config.EnvKey],
		}, nil
	}

	switch mode {
	case "sqlite-backup":
		res, err := provisionSQLite(ctx, opts, forceReset)
		if res != nil {
			res.DurationMS = time.Since(start).Milliseconds()
		}
		return res, err
	case "pg-template":
		res, err := provisionPostgres(ctx, opts, forceReset)
		if res != nil {
			res.DurationMS = time.Since(start).Milliseconds()
		}
		return res, err
	case "mysql", "mysql-pool", "mysql-schema":
		res, err := provisionMySQL(ctx, opts, forceReset)
		if res != nil {
			res.DurationMS = time.Since(start).Milliseconds()
		}
		return res, err
	default:
		return nil, aperr.New("DB_UNSUPPORTED_MODE", fmt.Sprintf("unsupported database mode %q", mode), "set [database] mode to sqlite-backup, pg-template, mysql, or none")
	}
}

// Drop deletes the isolated database clone created for a worktree without touching the golden database.
func Drop(ctx context.Context, opts Options, dbName, dbPath string) error {
	mode := opts.Config.Mode
	if mode == "" || mode == "none" {
		return nil
	}
	switch mode {
	case "sqlite-backup":
		original := sqliteDestPath(opts.WorktreeRoot, opts.Slug)
		if dbPath == "" {
			dbPath = original
		}
		// Provisioning can return the caller's spelling. Resolve only the trusted root, not the supplied clone path.
		expected := sqliteDestPath(gitwt.NormalizePath(opts.WorktreeRoot), opts.Slug)
		requested := filepath.Clean(dbPath)
		if !filepath.IsLocal(opts.Slug) || filepath.Base(opts.Slug) != opts.Slug || (requested != original && requested != expected) {
			return fmt.Errorf("unexpected SQLite clone path")
		}
		for _, p := range []string{filepath.Dir(filepath.Dir(expected)), filepath.Dir(expected), expected} {
			if fi, e := os.Lstat(p); os.IsNotExist(e) {
				continue
			} else if e != nil {
				return e
			} else if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || gitwt.NormalizePath(p) != p {
				return fmt.Errorf("refusing redirected SQLite clone path")
			}
		}
		if e := removeSQLite(expected); e != nil {
			return e
		}
		if e := os.Remove(expected + sqliteMigrating); e != nil && !os.IsNotExist(e) {
			return e
		}
		shadow := envfile.ShadowName(expected)
		if !shadowOwned(shadow) {
			return nil
		}
		if e := removeSQLite(shadow); e != nil {
			return e
		}
		return os.Remove(shadow + sqliteOwned)
	case "pg-template":
		if dbName == "" || !strings.Contains(dbName, "_av_") {
			return nil
		}
		return dropPostgres(ctx, opts, dbName)
	case "mysql", "mysql-pool", "mysql-schema":
		if dbName == "" || !strings.Contains(dbName, "_av_") {
			return nil
		}
		return dropMySQL(ctx, opts, dbName)
	default:
		return nil
	}
}

func sqliteDestPath(worktreeRoot, slug string) string {
	return filepath.Join(worktreeRoot, ".arboveil", "db", slug+".sqlite")
}

func resolveSQLiteGoldenPath(opts Options) string {
	candidates := []string{}
	inRepo := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(opts.MainRepoRoot, filepath.FromSlash(path))
	}
	if opts.Config.GoldenPath != "" {
		candidates = append(candidates, inRepo(opts.Config.GoldenPath))
	}
	envKey := opts.Config.EnvKey
	if envKey == "" {
		envKey = "DB_DATABASE"
	}
	for _, key := range []string{envKey, "DATABASE_URL"} {
		v := strings.TrimSpace(opts.MainEnv[key])
		if path, ok := envfile.SQLitePath(v); ok {
			// Prisma reads a relative file: path from the folder of its schema.
			if _, err := os.Stat(inRepo("prisma/schema.prisma")); err == nil && !filepath.IsAbs(path) && strings.HasPrefix(v, "file:") {
				candidates = append(candidates, inRepo(filepath.Join("prisma", path)))
			}
			candidates = append(candidates, inRepo(path))
		} else if v != "" && v != ":memory:" && !strings.Contains(v, "://") {
			candidates = append(candidates, inRepo(v))
		}
	}
	candidates = append(candidates,
		inRepo("database/database.sqlite"),
		inRepo("data/app.sqlite"),
		inRepo("dev.db"),
		inRepo("prisma/dev.db"),
	)
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return candidates[0]
}

// SQLiteOnlineBackup copies srcPath to dstPath using SQLite's native Online Backup API (WAL-safe).
func SQLiteOnlineBackup(ctx context.Context, srcPath, dstPath string) error {
	return sqliteBackup(ctx, srcPath, dstPath, func() error { return nil })
}

// sqliteBackup calls ready once the copy is complete and dstPath is about to change.
func sqliteBackup(ctx context.Context, srcPath, dstPath string, ready func() error) error {
	if _, err := os.Stat(srcPath); err != nil {
		return aperr.Wrap(err, "SQLITE_GOLDEN_MISSING",
			fmt.Sprintf("golden SQLite database not found at %s", srcPath),
			"create or seed the golden SQLite database, or set [database] golden_path in arboveil.toml")
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}

	var rb [6]byte
	_, _ = rand.Read(rb[:])
	stagePath := dstPath + ".tmp." + hex.EncodeToString(rb[:])
	defer func() {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(stagePath + suffix)
		}
	}()

	srcDSN := sqliteURI(srcPath) + "?_pragma=busy_timeout(10000)"
	srcDB, err := sql.Open("sqlite", srcDSN)
	if err != nil {
		return fmt.Errorf("failed to open golden sqlite db: %w", err)
	}
	defer srcDB.Close()

	conn, err := srcDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire sqlite connection: %w", err)
	}
	defer conn.Close()

	type backuper interface {
		NewBackup(dstUri string) (*sqlite.Backup, error)
	}

	dstURI := sqliteURI(stagePath) + "?_pragma=busy_timeout(10000)"
	err = conn.Raw(func(driverConn any) error {
		bkr, ok := driverConn.(backuper)
		if !ok {
			return fmt.Errorf("sqlite driver connection does not expose NewBackup")
		}
		b, err := bkr.NewBackup(dstURI)
		if err != nil {
			return fmt.Errorf("sqlite3_backup_init failed: %w", err)
		}
		var stepErr error
		// Copy in 64-page batches so concurrent WAL writers on the golden DB are never starved.
		for {
			more, serr := b.Step(64)
			if serr != nil {
				lower := strings.ToLower(serr.Error())
				if strings.Contains(lower, "busy") || strings.Contains(lower, "locked") {
					time.Sleep(15 * time.Millisecond)
					continue
				}
				stepErr = serr
				break
			}
			if !more {
				break
			}
		}
		finErr := b.Finish()
		if stepErr != nil {
			return stepErr
		}
		return finErr
	})
	if err != nil {
		return aperr.Wrap(err, "SQLITE_BACKUP_FAILED", fmt.Sprintf("SQLite Online Backup failed: %v", err), "check golden SQLite file permissions")
	}

	if err := ready(); err != nil {
		return err
	}

	// Ensure no stale WAL/SHM sidecars remain beside dstPath before atomic swap.
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(dstPath + suffix)
	}
	// On Windows, os.Rename cannot overwrite an existing file atomically if another handle holds it; remove first if present.
	if _, err := os.Stat(dstPath); err == nil {
		if rerr := os.Remove(dstPath); rerr != nil {
			return aperr.Wrap(rerr, "SQLITE_SWAP_FAILED",
				fmt.Sprintf("cannot replace worktree SQLite DB %s (stop running services first): %v", dstPath, rerr),
				"arboveil down --json && arboveil db reset --json")
		}
	}
	if err := os.Rename(stagePath, dstPath); err != nil {
		return aperr.Wrap(err, "SQLITE_RENAME_FAILED", fmt.Sprintf("failed to move SQLite backup into place: %v", err), "retry arboveil db reset --json")
	}
	return nil
}

// sqliteMigrating marks a clone whose migrate_cmd has not finished.
const sqliteMigrating = ".migrating"

func removeSQLite(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// insideWorktree creates dir, refusing one that leads outside the worktree.
func insideWorktree(worktree, dir string) error {
	root, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return err
	}
	// The part that exists is checked first: creating beneath a link would write outside the worktree.
	existing := dir
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !os.IsNotExist(err) || existing == filepath.Dir(existing) {
			return err
		}
		existing = filepath.Dir(existing)
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
		return redirected(dir)
	}
	// EvalSymlinks does not follow a Windows junction, which Lstat reports as irregular.
	for p := existing; p != filepath.Clean(worktree) && p != filepath.Dir(p); p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeIrregular != 0 {
			return redirected(dir)
		}
	}
	return os.MkdirAll(dir, 0o755)
}

// sqliteTarget refuses a clone path that leads outside the worktree.
func sqliteTarget(worktree, dest string) error {
	if err := insideWorktree(worktree, filepath.Dir(dest)); err != nil {
		return err
	}
	if info, err := os.Lstat(dest); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return redirected(dest)
	}
	return nil
}

func redirected(path string) error {
	return aperr.New("SQLITE_PATH_REDIRECTED", fmt.Sprintf("refusing SQLite path %s that leads outside the worktree", path), "remove the link and run arboveil hydrate --json")
}

// placeMarker creates path anew inside the worktree. A link already at path is removed, never written
// through.
func placeMarker(worktree, path string) error {
	if err := insideWorktree(worktree, filepath.Dir(path)); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// sqliteURI is path as a file: URI, where ?, # and % would otherwise read as syntax.
func sqliteURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(path))
}

func provisionSQLite(ctx context.Context, opts Options, forceReset bool) (*Result, error) {
	golden := resolveSQLiteGoldenPath(opts)
	dest := sqliteDestPath(opts.WorktreeRoot, opts.Slug)
	migrate := strings.TrimSpace(opts.Config.MigrateCmd) != ""
	source := opts.Config.TemplateSource
	result := &Result{
		Mode:     "sqlite-backup",
		DBName:   filepath.Base(dest),
		DBPath:   dest,
		EnvValue: dest,
		Reset:    forceReset,
	}
	if err := ClaimShadow(ctx, opts); err != nil {
		return nil, err
	}
	// A linked directory would have the removals below reach files outside the worktree.
	if err := sqliteTarget(opts.WorktreeRoot, dest); err != nil {
		return nil, err
	}
	_, goldenErr := os.Stat(golden)
	// Without a golden file, or when asked to, migrate_cmd alone builds the database.
	bootstrap := migrate && (source == "migrate" || source != "base" && os.IsNotExist(goldenErr))
	if !bootstrap {
		result.GoldenPath = golden
	}

	_, destErr := os.Stat(dest)
	// The marker outlives an interrupted migration, whose half-built file is not reused.
	_, markerErr := os.Stat(dest + sqliteMigrating)
	if !forceReset && !os.IsNotExist(destErr) && markerErr != nil {
		return result, nil
	}
	// The marker goes down just before dest changes: a file published without it would be reused
	// unmigrated, and one placed earlier would condemn the good copy a failed backup left alone.
	mark := func() error {
		if !migrate {
			return nil
		}
		return placeMarker(opts.WorktreeRoot, dest+sqliteMigrating)
	}
	if bootstrap {
		if err := removeSQLite(dest); err != nil {
			return nil, aperr.Wrap(err, "SQLITE_SWAP_FAILED", fmt.Sprintf("cannot replace worktree SQLite DB %s (stop running services first): %v", dest, err), "arboveil down --json && arboveil db reset --json")
		}
		if err := mark(); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if err := sqliteBackup(ctx, golden, dest, mark); err != nil {
		return nil, err
	}
	if migrate {
		if err := runMigrateCmd(opts, dest); err != nil {
			_ = removeSQLite(dest)
			return nil, aperr.Wrap(err, "SQLITE_MIGRATE_FAILED", fmt.Sprintf("migrate_cmd failed for %s: %v", dest, err), migrateFix)
		}
	}
	if err := os.Remove(dest + sqliteMigrating); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return result, nil
}

// --- MySQL / MariaDB Isolated DB Provisioning & Cloning ---

func mysqlAdminDSN(opts Options) (dsn string, baseDB string, err error) {
	if raw := strings.TrimSpace(opts.Config.DSN); raw != "" {
		return parseMySQLAdminSource(raw, opts.Project)
	}
	if opts.Config.EnvKey != "" {
		if v := strings.TrimSpace(opts.MainEnv[opts.Config.EnvKey]); strings.Contains(v, "://") {
			return parseMySQLAdminSource(v, opts.Project)
		}
	}
	if v := strings.TrimSpace(opts.MainEnv["DATABASE_URL"]); strings.HasPrefix(strings.ToLower(v), "mysql") || strings.HasPrefix(strings.ToLower(v), "mariadb") {
		if _, hasHost := opts.MainEnv["DB_HOST"]; !hasHost {
			return parseMySQLAdminSource(v, opts.Project)
		}
	}
	host := envOr(opts.MainEnv, "DB_HOST", "127.0.0.1")
	port := envOr(opts.MainEnv, "DB_PORT", "3306")
	user := envOr(opts.MainEnv, "DB_USERNAME", envOr(opts.MainEnv, "MYSQL_USER", "root"))
	pass := envOr(opts.MainEnv, "DB_PASSWORD", envOr(opts.MainEnv, "MYSQL_PASSWORD", ""))
	baseDB = envOr(opts.MainEnv, opts.Config.EnvKey, opts.Project)

	cfg := mysql.NewConfig()
	cfg.User = user
	cfg.Passwd = pass
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%s", host, port)
	cfg.Timeout = 5 * time.Second
	return cfg.FormatDSN(), baseDB, nil
}

func parseMySQLAdminSource(raw, fallbackProject string) (string, string, error) {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", "", aperr.Wrap(err, "MYSQL_INVALID_DSN", fmt.Sprintf("invalid MySQL URL: %v", err), "check DATABASE_URL or [database].dsn")
		}
		baseDB := strings.TrimPrefix(u.Path, "/")
		if baseDB == "" {
			baseDB = fallbackProject
		}
		cfg := mysql.NewConfig()
		if u.User != nil {
			cfg.User = u.User.Username()
			cfg.Passwd, _ = u.User.Password()
		}
		if cfg.User == "" {
			cfg.User = "root"
		}
		host := u.Hostname()
		if host == "" {
			host = "127.0.0.1"
		}
		port := u.Port()
		if port == "" {
			port = "3306"
		}
		cfg.Net = "tcp"
		cfg.Addr = fmt.Sprintf("%s:%s", host, port)
		cfg.Timeout = 5 * time.Second
		return cfg.FormatDSN(), baseDB, nil
	}
	cfg, perr := mysql.ParseDSN(raw)
	if perr != nil {
		return "", "", aperr.Wrap(perr, "MYSQL_INVALID_DSN", fmt.Sprintf("invalid MySQL DSN: %v", perr), "check [database].dsn in arboveil.toml")
	}
	baseDB := cfg.DBName
	if baseDB == "" {
		baseDB = fallbackProject
	}
	cfg.DBName = ""
	cfg.MultiStatements = false
	return cfg.FormatDSN(), baseDB, nil
}

func provisionMySQL(ctx context.Context, opts Options, forceReset bool) (*Result, error) {
	adminDSN, baseDB, err := mysqlAdminDSN(opts)
	if err != nil {
		return nil, err
	}
	wtDB := SanitizeDBName(baseDB, opts.Slug)
	if err := assertValidIdent(wtDB); err != nil {
		return nil, err
	}

	conn, err := sql.Open("mysql", adminDSN)
	if err != nil {
		return nil, aperr.Wrap(err, "MYSQL_CONNECT_FAILED", fmt.Sprintf("failed to open MySQL driver: %v", err), "check MySQL connection settings")
	}
	defer conn.Close()

	if err := conn.PingContext(ctx); err != nil {
		return nil, aperr.Wrap(err, "MYSQL_UNREACHABLE", fmt.Sprintf("cannot reach MySQL/MariaDB server: %v", err), "start MySQL/MariaDB or check DB_HOST/DB_PORT in .env")
	}

	var existing string
	if err := conn.QueryRowContext(ctx, `SELECT SCHEMA_NAME FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, wtDB).Scan(&existing); err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if existing != "" && opts.standby {
		return nil, fmt.Errorf("standby name already in use")
	}
	// The name is computed from the branch, so whatever already has it may be anyone's.
	if existing != "" {
		if ok, err := ownsMySQL(ctx, conn, opts, wtDB); err != nil || !ok {
			return nil, errors.Join(taken("DB_NOT_OWNED", wtDB), err)
		}
	}
	shadow, err := shadowFor(opts, wtDB)
	if err != nil {
		return nil, err
	}
	// A spare's shadow waits until the spare is on record, which is what a later cleanup goes by.
	if shadow != "" && !opts.standby {
		if err := ensureMySQLShadow(ctx, conn, opts, shadow); err != nil {
			return nil, err
		}
	}
	if existing != "" && !forceReset {
		return &Result{
			Warm:     opts.claimed,
			Mode:     opts.Config.Mode,
			DBName:   wtDB,
			EnvValue: wtDB,
		}, nil
	}

	source := opts.Config.TemplateSource
	migrate := strings.TrimSpace(opts.Config.MigrateCmd) != ""
	copyBase := baseDB != "" && baseDB != wtDB && (source == "base" || source != "migrate" && !migrate)
	// A missing base is refused before the old database is gone.
	if source == "base" {
		var found string
		if err := conn.QueryRowContext(ctx, `SELECT SCHEMA_NAME FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, baseDB).Scan(&found); err != nil {
			return nil, aperr.Wrap(err, "MYSQL_BASE_MISSING", fmt.Sprintf("cannot find MySQL database %s to copy: %v", baseDB, err), `create it, or set [database] template_source = "migrate" in arboveil.toml`)
		}
	}

	if existing != "" && forceReset {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", wtDB)); err != nil {
			return nil, aperr.Wrap(err, "MYSQL_DROP_FAILED", fmt.Sprintf("failed to drop MySQL DB %s: %v", wtDB, err), "check MySQL DROP privilege")
		}
		if opts.Ledger != nil {
			if err := opts.Ledger.Forget(wtDB); err != nil {
				return nil, err
			}
		}
	}

	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", wtDB)); err != nil {
		return nil, aperr.Wrap(err, "MYSQL_CREATE_FAILED", fmt.Sprintf("failed to create MySQL DB %s: %v", wtDB, err), "check MySQL CREATE privilege")
	}
	recorded := false
	token := ""
	dropOnFail := func() {
		// A recorded spare is the standby's to drop, with its shadow: a second DROP of the name could
		// take what was made there since.
		if opts.standby && recorded {
			return
		}
		if err := dropMadeMySQL(conn, wtDB, token); err == nil && !opts.standby && opts.Ledger != nil {
			_ = opts.Ledger.Forget(wtDB)
		}
	}

	token, err = markMySQL(ctx, conn, wtDB)
	if err != nil {
		dropOnFail()
		return nil, err
	}
	record := opts.onCreate
	if record == nil {
		record = opts.created
	}
	if err := record(wtDB, token); err != nil {
		dropOnFail()
		return nil, err
	}
	recorded = true
	if shadow != "" && opts.standby {
		if err := ensureMySQLShadow(ctx, conn, opts, shadow); err != nil {
			dropOnFail()
			return nil, err
		}
	}
	if copyBase {
		if cerr := cloneMySQLSchemaAndData(ctx, conn, baseDB, wtDB); cerr != nil {
			dropOnFail()
			return nil, aperr.Wrap(cerr, "MYSQL_CLONE_FAILED", fmt.Sprintf("failed to clone golden MySQL DB %s -> %s: %v", baseDB, wtDB, cerr), "configure migrate_cmd in arboveil.toml")
		}
	}
	if migrate {
		if merr := migrateMySQL(ctx, opts, wtDB); merr != nil {
			// A migration still writing keeps its database.
			var running *supervisor.StillRunning
			if !errors.As(merr, &running) {
				dropOnFail()
			}
			return nil, aperr.Wrap(merr, "MYSQL_MIGRATE_FAILED", fmt.Sprintf("migrate_cmd failed for %s: %v", wtDB, merr), migrateFix)
		}
	}

	return &Result{
		Mode:     opts.Config.Mode,
		DBName:   wtDB,
		EnvValue: wtDB,
		Reset:    forceReset,
	}, nil
}

func mysqlExists(ctx context.Context, conn *sql.DB, name string) (bool, error) {
	var count int
	err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, name).Scan(&count)
	return count > 0, err
}

// mysqlMarker is the routine arboveil leaves in each database it makes. MySQL gives a database no ID, so
// the token in the routine's comment is what tells it from one made later under the same name. A routine
// and not a table: tools that rebuild a schema drop its tables, and some refuse a database holding one.
const mysqlMarker = "_arboveil_owner"

// markMySQL marks a database just made and returns the token its record has to carry.
func markMySQL(ctx context.Context, conn *sql.DB, name string) (string, error) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	token := hex.EncodeToString(b[:])
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE PROCEDURE `%s`.`%s`() COMMENT '%s' DO 0", name, mysqlMarker, token)); err != nil {
		return "", aperr.Wrap(err, "MYSQL_MARK_FAILED", fmt.Sprintf("failed to mark database %s as arboveil's: %v", name, err), "grant CREATE ROUTINE on the worktree databases, then run the command again")
	}
	return token, nil
}

// mysqlToken reads the mark name carries, or nothing.
func mysqlToken(ctx context.Context, conn *sql.DB, name string) (string, error) {
	var token string
	err := conn.QueryRowContext(ctx, `SELECT ROUTINE_COMMENT FROM INFORMATION_SCHEMA.ROUTINES WHERE ROUTINE_SCHEMA = ? AND ROUTINE_NAME = ? AND ROUTINE_TYPE = 'PROCEDURE'`, name, mysqlMarker).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return token, err
}

// dropMadeMySQL drops a database this run made, unless one without its mark has taken the name since.
// An empty token is for a database that could not be marked, just after it was made.
func dropMadeMySQL(conn *sql.DB, name, token string) error {
	if token != "" {
		now, err := mysqlToken(context.Background(), conn, name)
		if err != nil || now != token {
			return err
		}
	}
	_, err := conn.ExecContext(context.Background(), fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", name))
	return err
}

// ownsMySQL reports whether name still carries the token recorded when arboveil made it.
func ownsMySQL(ctx context.Context, conn *sql.DB, opts Options, name string) (bool, error) {
	token, err := mysqlToken(ctx, conn, name)
	if err != nil || token == "" {
		return false, err
	}
	return opts.owns(name, token)
}

// ensureMySQLShadow creates the shadow database, or accepts one arboveil made.
func ensureMySQLShadow(ctx context.Context, conn *sql.DB, opts Options, name string) error {
	found, err := mysqlExists(ctx, conn, name)
	if err != nil {
		return err
	}
	if found {
		if ok, err := ownsMySQL(ctx, conn, opts, name); err != nil || !ok {
			return errors.Join(shadowTaken(name), err)
		}
		return nil
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", name)); err != nil {
		return aperr.Wrap(err, "MYSQL_CREATE_FAILED", fmt.Sprintf("failed to create shadow database %s: %v", name, err), "check MySQL CREATE privilege")
	}
	token, err := markMySQL(ctx, conn, name)
	if err != nil {
		return errors.Join(err, dropMadeMySQL(conn, name, ""))
	}
	// Unrecorded, it would be refused from now on and removed by nothing.
	if err := opts.created(name, token); err != nil {
		return errors.Join(err, dropMadeMySQL(conn, name, token))
	}
	return nil
}

func dropMySQL(ctx context.Context, opts Options, dbName string) error {
	if err := assertValidIdent(dbName); err != nil {
		return err
	}
	adminDSN, baseDB, err := mysqlAdminDSN(opts)
	if err != nil {
		return err
	}
	if strings.EqualFold(dbName, baseDB) {
		return nil
	}
	conn, err := sql.Open("mysql", adminDSN)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, name := range []string{dbName, envfile.ShadowName(dbName)} {
		found, err := mysqlExists(ctx, conn, name)
		if err != nil {
			return err
		}
		// A database already gone leaves only its record to retire.
		if found {
			if ok, err := ownsMySQL(ctx, conn, opts, name); err != nil {
				return err
			} else if !ok {
				opts.kept(name)
				continue
			}
			if _, err := conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", name)); err != nil {
				return err
			}
		}
		if opts.Ledger != nil {
			if err := opts.Ledger.Forget(name); err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateEnv(mode, envKey, dbName, server string, baseEnv map[string]string, caller []string) map[string]string {
	env := Inherited(caller, baseEnv)
	// Migration tools read DB_DATABASE whatever env_key names.
	if env["DB_DATABASE"] == "" {
		env["DB_DATABASE"] = dbName
	}
	maps.Copy(env, envfile.ChildDatabaseVars(env, server, envKey, mode, dbName))
	return env
}

// Inherited is what a worktree's processes can see: the caller's environment, or this process's when no
// other was sent, and the worktree's files over it.
func Inherited(caller []string, worktree map[string]string) map[string]string {
	if caller == nil {
		caller = os.Environ()
	}
	env := map[string]string{}
	for _, pair := range caller {
		if k, v, ok := strings.Cut(pair, "="); ok && k != "" {
			env[k] = v
		}
	}
	maps.Copy(env, worktree)
	return env
}

const shadowKey = "SHADOW_DATABASE_URL"

// shadowFor names the shadow database a migration or the app is given, or nothing. Prisma empties that
// database, so an address that cannot be shown to be the worktree's shadow stops the caller: one in a
// file has to be the shadow already, one only inherited has to be rewritable to it.
func shadowFor(opts Options, dbName string) (string, error) {
	env := Inherited(opts.CallerEnv, opts.WorktreeEnv)
	value := env[shadowKey]
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	if _, ok := envfile.IsolatedDatabaseVars(env, Server(opts), opts.Config.EnvKey, opts.Config.Mode, dbName)[shadowKey]; !ok {
		return "", shadowUnverified()
	}
	return envfile.ShadowName(dbName), nil
}

func shadowUnverified() error {
	return aperr.New("SHADOW_DB_UNVERIFIED", shadowKey+" does not name a shadow database arboveil can check",
		"point it at the worktree database's server, or remove it from the env files and [env.rewrite]")
}

// writtenShadow is shadowFor for the settings dbName's own tools are about to read, or already do: a
// value in a file must be that shadow already. A build or a spare runs with another database's files,
// and is given its own address in the environment instead.
func writtenShadow(opts Options, dbName string) (string, error) {
	name, err := shadowFor(opts, dbName)
	value, inFile := opts.WorktreeEnv[shadowKey]
	if name == "" || !inFile {
		return name, err
	}
	env := Inherited(opts.CallerEnv, opts.WorktreeEnv)
	if envfile.IsolatedDatabaseVars(env, Server(opts), opts.Config.EnvKey, opts.Config.Mode, dbName)[shadowKey] != value {
		return "", shadowUnverified()
	}
	return name, nil
}

// Server is the host:port the worktree's database is on, the only place its shadow database can be.
func Server(o Options) string {
	endpoint, err := Endpoint(o)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(endpoint, "tcp:")
}

// sqliteOwned is a second link to a shadow file arboveil made. It shows that the file is that one, not
// something put at its name since.
const sqliteOwned = ".owned"

func shadowOwned(path string) bool {
	file, err := os.Lstat(path)
	marker, markerErr := os.Lstat(path + sqliteOwned)
	return err == nil && markerErr == nil && file.Mode().IsRegular() && os.SameFile(file, marker)
}

// CheckTarget refuses a worktree database arboveil would not provision. Hydrate asks before any env file
// names it, so a refused setup leaves no app pointed at someone else's data.
func CheckTarget(ctx context.Context, o Options) error {
	wtDB, path, _ := ResolveTarget(o)
	switch o.Config.Mode {
	case "sqlite-backup":
		return sqliteTarget(o.WorktreeRoot, path)
	case "pg-template":
		dsn, _, err := postgresAdminDSN(o)
		if err != nil {
			return err
		}
		pool, err := sql.Open("pgx", dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		conn, err := pool.Conn(ctx)
		if err != nil {
			return aperr.Wrap(err, "PG_UNREACHABLE", fmt.Sprintf("cannot reach PostgreSQL server: %v", err), "start PostgreSQL or check [database].dsn")
		}
		defer conn.Close()
		return pgStillOwned(ctx, conn, o, wtDB)
	case "mysql", "mysql-pool", "mysql-schema":
		dsn, _, err := mysqlAdminDSN(o)
		if err != nil {
			return err
		}
		conn, err := sql.Open("mysql", dsn)
		if err != nil {
			return err
		}
		defer conn.Close()
		if err := conn.PingContext(ctx); err != nil {
			return aperr.Wrap(err, "MYSQL_UNREACHABLE", fmt.Sprintf("cannot reach MySQL/MariaDB server: %v", err), "start MySQL/MariaDB or check DB_HOST/DB_PORT in .env")
		}
		if found, err := mysqlExists(ctx, conn, wtDB); err != nil || !found {
			return err
		}
		if ok, err := ownsMySQL(ctx, conn, o, wtDB); err != nil || !ok {
			return errors.Join(taken("DB_NOT_OWNED", wtDB), err)
		}
	}
	return nil
}

// ClaimShadow makes the database or file a worktree's SHADOW_DATABASE_URL will name, which Prisma
// empties. Anything else already at that name is left alone and refused.
func ClaimShadow(ctx context.Context, o Options) error {
	switch o.Config.Mode {
	case "sqlite-backup":
		return claimSQLiteShadow(o)
	case "pg-template":
		wtDB, _, _ := ResolveTarget(o)
		if name, err := writtenShadow(o, wtDB); name == "" {
			return err
		}
		dsn, _, err := postgresAdminDSN(o)
		if err != nil {
			return err
		}
		pool, err := sql.Open("pgx", dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		conn, err := pool.Conn(ctx)
		if err != nil {
			return aperr.Wrap(err, "PG_UNREACHABLE", fmt.Sprintf("cannot reach PostgreSQL server: %v", err), "start PostgreSQL or check [database].dsn")
		}
		defer conn.Close()
		return ensurePostgresShadow(ctx, conn, o, wtDB)
	case "mysql", "mysql-pool", "mysql-schema":
		wtDB, _, _ := ResolveTarget(o)
		name, err := writtenShadow(o, wtDB)
		if name == "" {
			return err
		}
		dsn, _, err := mysqlAdminDSN(o)
		if err != nil {
			return err
		}
		conn, err := sql.Open("mysql", dsn)
		if err != nil {
			return err
		}
		defer conn.Close()
		if err := conn.PingContext(ctx); err != nil {
			return aperr.Wrap(err, "MYSQL_UNREACHABLE", fmt.Sprintf("cannot reach MySQL/MariaDB server: %v", err), "start MySQL/MariaDB or check DB_HOST/DB_PORT in .env")
		}
		return ensureMySQLShadow(ctx, conn, o, name)
	}
	return nil
}

func claimSQLiteShadow(o Options) error {
	path, err := writtenShadow(o, sqliteDestPath(o.WorktreeRoot, o.Slug))
	if path == "" {
		return err
	}
	_, statErr := os.Lstat(path)
	if statErr != nil && !os.IsNotExist(statErr) {
		return statErr
	}
	if statErr == nil && !shadowOwned(path) {
		return shadowTaken(path)
	}
	if err := insideWorktree(o.WorktreeRoot, filepath.Dir(path)); err != nil {
		return err
	}
	if statErr == nil {
		return nil
	}
	// A marker left by a file that is gone proves nothing about the next one.
	if err := os.Remove(path + sqliteOwned); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Close(), os.Link(path, path+sqliteOwned)); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

var keywordPassword = regexp.MustCompile(`(?:^|\s)password\s*=\s*('[^']*'|\S+)`)

// migrateFix never repeats migrate_cmd, which can carry credentials.
const migrateFix = "fix migrate_cmd in arboveil.toml, then run arboveil db reset --json"

// scrubOutput removes the credentials of every DSN in env, whatever its key, from a command's output.
func scrubOutput(env map[string]string, out string) string {
	m := redact.NewMasker()
	for k, v := range env {
		m.AddEnv(k, v)
		u, err := url.Parse(v)
		if err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok {
				m.Add(pw)
				_, raw, _ := strings.Cut(u.User.String(), ":")
				m.Add(raw)
				m.Add(v)
			}
		}
		if err == nil {
			// A driver takes these from the query with or without userinfo, escaped or not.
			for _, param := range strings.Split(u.RawQuery, "&") {
				key, raw, _ := strings.Cut(param, "=")
				key, _ = url.QueryUnescape(key)
				if key != "password" && key != "sslpassword" {
					continue
				}
				m.Add(raw)
				if decoded, err := url.QueryUnescape(raw); err == nil {
					m.Add(decoded)
				}
				m.Add(v)
			}
		}
		for _, match := range keywordPassword.FindAllStringSubmatch(v, -1) {
			m.Add(strings.Trim(match[1], "'"))
		}
		if cfg, err := mysql.ParseDSN(v); err == nil && cfg.Passwd != "" {
			m.Add(cfg.Passwd)
			m.Add(v)
		}
	}
	return m.Scrub(out)
}

// ResetEnv is the environment a reset migrates with: what hydrate would write, beneath what the
// worktree's files already hold. A worktree never hydrated has only the former. slug and webhookURL are
// the lease's own, which o.Slug is not for a claimed spare.
func ResetEnv(o Options, cfg *config.Config, slug, webhookURL string, masker *redact.Masker) (map[string]string, error) {
	_, _, value := ResolveTarget(o)
	env, err := envfile.Isolated(o.MainRepoRoot, o.WorktreeRoot, cfg, envfile.RewriteContext{WorktreeSlug: slug, DBDatabase: value, MainEnv: o.MainEnv, DBServer: Server(o)}, masker)
	if err != nil {
		return nil, err
	}
	maps.Copy(env, o.WorktreeEnv)
	// Without migrate_cmd a reset only copies data, which reaches none of the guarded services.
	if strings.TrimSpace(o.Config.MigrateCmd) != "" {
		if guard := unsetGuard(o, cfg, env, slug, webhookURL); guard != "" {
			return nil, aperr.New("DB_RESET_NEEDS_HYDRATE", fmt.Sprintf("this worktree has no isolated %s settings, so migrate_cmd could reach the main checkout's", guard), "arboveil hydrate --json")
		}
	}
	return env, nil
}

// unsetGuard names an enabled guard under which a migration given env would still reach a service of
// the main checkout, or nothing.
func unsetGuard(o Options, cfg *config.Config, env map[string]string, slug, webhookURL string) string {
	main, got := Inherited(o.CallerEnv, o.MainEnv), Inherited(o.CallerEnv, env)
	prefix := envfile.RedisPrefix(slug)
	// A hydrate isolates by a key prefix, which a suffixed REDIS_PREFIX also is, or by a database number.
	// CACHE_PREFIX separates only the cache, so it counts for neither.
	own := got["REDIS_PREFIX"]
	prefixed := own == prefix || own != main["REDIS_PREFIX"] && strings.HasSuffix(own, "_"+strings.ReplaceAll(slug, "-", "_"))
	if cfg.Guard.RedisIsolate && envfile.ReadRedis(main).Present && !prefixed && !envfile.SeparateDatabase(main, got) {
		return "Redis"
	}
	if cfg.Guard.MailSink && (main["MAIL_HOST"] != "" || main["MAIL_MAILER"] != "") {
		local := got["MAIL_HOST"] == "127.0.0.1" || got["MAIL_HOST"] == "localhost"
		if !local || got["MAIL_PORT"] == "" || got["MAIL_PORT"] == main["MAIL_PORT"] {
			return "mail"
		}
	}
	if cfg.Guard.WebhookSink && got["ARBOVEIL_WEBHOOK_URL"] != webhookURL {
		for key := range main {
			if strings.Contains(key, "WEBHOOK") && !strings.HasPrefix(key, "ARBOVEIL_") {
				return "webhook"
			}
		}
	}
	return ""
}

// runMigrateCmd runs migrate_cmd in the worktree, so it applies that branch's migrations.
func runMigrateCmd(o Options, dbName string) error {
	caller := o.CallerEnv
	if caller == nil {
		caller = os.Environ()
	}
	cmd := shell.Command(o.Config.MigrateCmd)
	cmd.Dir = o.WorktreeRoot
	if _, err := shadowFor(o, dbName); err != nil {
		return err
	}
	env := migrateEnv(o.Config.Mode, o.Config.EnvKey, dbName, Server(o), o.WorktreeEnv, caller)
	// A staging build is given the worktree's shadow database, which exists; one named after the staging
	// database would not, and nothing would drop it.
	if o.Config.Mode == "pg-template" {
		if _, base, err := postgresAdminDSN(o); err == nil {
			shadow := env["SHADOW_DATABASE_URL"]
			if u, err := url.Parse(shadow); err == nil && u.Path == "/"+envfile.ShadowName(dbName) {
				env["SHADOW_DATABASE_URL"], _ = envfile.RewriteDatabaseURL(shadow, envfile.ShadowName(SanitizeDBName(base, o.Slug)))
			}
		}
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, scrubOutput(env, strings.TrimSpace(string(out))))
	}
	return nil
}

func envOr(m map[string]string, key, fallback string) string {
	if m != nil {
		if v := strings.TrimSpace(m[key]); v != "" {
			return v
		}
	}
	return fallback
}

// Endpoint identifies the database server without persisting credentials. Cleanup must not silently switch servers.
func Endpoint(o Options) (string, error) {
	switch o.Config.Mode {
	case "pg-template":
		raw, _, e := postgresAdminDSN(o)
		if e != nil {
			return "", e
		}
		u, e := url.Parse(raw)
		if e != nil {
			return "", e
		}
		q := u.Query()
		if q.Get("host") == "" && q.Get("port") == "" {
			return u.Host, nil
		}
		host, port := u.Hostname(), u.Port()
		if v := q.Get("host"); v != "" {
			host = v
		}
		if v := q.Get("port"); v != "" {
			port = v
		}
		return net.JoinHostPort(host, port), nil
	case "mysql", "mysql-schema", "mysql-pool":
		raw, _, e := mysqlAdminDSN(o)
		if e != nil {
			return "", e
		}
		c, e := mysql.ParseDSN(raw)
		if e != nil {
			return "", e
		}
		return c.Net + ":" + c.Addr, nil
	}
	return "", nil
}

func Ping(ctx context.Context, o Options) error {
	var driver, dsn string
	var err error
	switch o.Config.Mode {
	case "sqlite-backup":
		p := resolveSQLiteGoldenPath(o)
		if _, e := os.Stat(p); e != nil {
			// Hydrate builds the database with migrate_cmd when there is nothing to copy.
			if os.IsNotExist(e) && strings.TrimSpace(o.Config.MigrateCmd) != "" && o.Config.TemplateSource != "base" {
				return nil
			}
			return e
		}
		if p == "" {
			return os.ErrNotExist
		}
		driver = "sqlite"
		dsn = sqliteURI(p) + "?mode=ro"
	case "pg-template":
		driver = "pgx"
		dsn, _, err = postgresAdminDSN(o)
	case "mysql", "mysql-schema", "mysql-pool":
		driver = "mysql"
		dsn, _, err = mysqlAdminDSN(o)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	conn, err := sql.Open(driver, dsn)
	if err != nil {
		return err
	}
	defer conn.Close()
	var one int
	return conn.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}
