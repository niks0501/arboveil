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

func (o Options) created(name, identity string) error {
	if o.Ledger == nil {
		return nil
	}
	return o.Ledger.Created(name, identity)
}

func shadowTaken(name string) error {
	return aperr.New("SHADOW_DB_NOT_OWNED",
		fmt.Sprintf("database %s already exists and arboveil has no record of creating it", name),
		"rename or drop that database yourself, then run the command again")
}

// Options configures database provisioning, reset, or teardown for one worktree.
type Options struct {
	// onCreate runs once a new MySQL database exists and before anything else uses it.
	onCreate         func(name string) error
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
		_, err := dropMySQL(ctx, opts, dbName)
		return err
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
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
		return aperr.New("SQLITE_PATH_REDIRECTED", fmt.Sprintf("refusing SQLite directory %s that leads outside the worktree", dir), "remove the link and run arboveil hydrate --json")
	}
	return nil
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
	if migrate {
		// The marker goes down first: a file published without it would be reused unmigrated.
		if err := placeMarker(opts.WorktreeRoot, dest+sqliteMigrating); err != nil {
			return nil, err
		}
	}
	if bootstrap {
		if err := removeSQLite(dest); err != nil {
			return nil, aperr.Wrap(err, "SQLITE_SWAP_FAILED", fmt.Sprintf("cannot replace worktree SQLite DB %s (stop running services first): %v", dest, err), "arboveil down --json && arboveil db reset --json")
		}
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if err := SQLiteOnlineBackup(ctx, golden, dest); err != nil {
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
	shadow := shadowFor(opts, wtDB)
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
	}

	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", wtDB)); err != nil {
		return nil, aperr.Wrap(err, "MYSQL_CREATE_FAILED", fmt.Sprintf("failed to create MySQL DB %s: %v", wtDB, err), "check MySQL CREATE privilege")
	}
	dropOnFail := func() {
		_, _ = conn.ExecContext(context.Background(), fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", wtDB))
	}

	if opts.onCreate != nil {
		if err := opts.onCreate(wtDB); err != nil {
			dropOnFail()
			return nil, err
		}
	}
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

// ensureMySQLShadow creates the shadow database, or accepts one arboveil recorded creating. MySQL has
// no identifier for a database, so the record is its server, base and name.
func ensureMySQLShadow(ctx context.Context, conn *sql.DB, opts Options, name string) error {
	found, err := mysqlExists(ctx, conn, name)
	if err != nil {
		return err
	}
	if found {
		if ok, err := opts.owns(name, ""); err != nil || !ok {
			return errors.Join(shadowTaken(name), err)
		}
		return nil
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", name)); err != nil {
		return aperr.Wrap(err, "MYSQL_CREATE_FAILED", fmt.Sprintf("failed to create shadow database %s: %v", name, err), "check MySQL CREATE privilege")
	}
	return opts.created(name, "")
}

// dropMySQL returns the names whose DROP the server accepted, also when a later step fails.
func dropMySQL(ctx context.Context, opts Options, dbName string) (dropped []string, err error) {
	if err := assertValidIdent(dbName); err != nil {
		return nil, err
	}
	adminDSN, baseDB, err := mysqlAdminDSN(opts)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(dbName, baseDB) {
		return nil, nil
	}
	conn, err := sql.Open("mysql", adminDSN)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName)); err != nil {
		return nil, err
	}
	dropped = []string{dbName}
	shadow := envfile.ShadowName(dbName)
	if ok, err := opts.owns(shadow, ""); err != nil || !ok {
		return dropped, err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", shadow)); err != nil {
		return dropped, err
	}
	return append(dropped, shadow), opts.Ledger.Forget(shadow)
}

func migrateEnv(mode, envKey, dbName, server string, baseEnv map[string]string, caller []string) map[string]string {
	envMap := make(map[string]string)
	for _, kv := range caller {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	for k, v := range baseEnv {
		envMap[k] = v
	}
	isolated := envfile.IsolatedDatabaseVars(envMap, server, envKey, mode, dbName)
	if envKey != "" {
		if rewritten, ok := envfile.RewriteDatabaseURL(envMap[envKey], dbName); ok {
			envMap[envKey] = rewritten
		} else {
			envMap[envKey] = dbName
		}
	}
	for k, v := range isolated {
		envMap[k] = v
	}
	if envKey != "DB_DATABASE" {
		if rewritten, ok := envfile.RewriteDatabaseURL(envMap["DB_DATABASE"], dbName); ok {
			envMap["DB_DATABASE"] = rewritten
		} else {
			envMap["DB_DATABASE"] = dbName
		}
	}
	return envMap
}

// Inherited is what a worktree's processes can see: services inherit the daemon's environment beneath
// the caller's, and the worktree's own files over both.
func Inherited(caller []string, worktree map[string]string) map[string]string {
	env := map[string]string{}
	for _, list := range [][]string{os.Environ(), caller} {
		for _, pair := range list {
			if k, v, ok := strings.Cut(pair, "="); ok && k != "" {
				env[k] = v
			}
		}
	}
	maps.Copy(env, worktree)
	return env
}

// shadowFor names the shadow database a migration or the app is given, or nothing. It reads the same
// variables they do, so what they are handed is what gets created and checked.
func shadowFor(opts Options, dbName string) string {
	env := Inherited(opts.CallerEnv, opts.WorktreeEnv)
	if _, ok := envfile.IsolatedDatabaseVars(env, Server(opts), opts.Config.EnvKey, opts.Config.Mode, dbName)["SHADOW_DATABASE_URL"]; ok {
		return envfile.ShadowName(dbName)
	}
	return ""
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

// ClaimShadow makes the database or file a worktree's SHADOW_DATABASE_URL will name, which Prisma
// empties. Anything else already at that name is left alone and refused.
func ClaimShadow(ctx context.Context, o Options) error {
	switch o.Config.Mode {
	case "sqlite-backup":
		return claimSQLiteShadow(o)
	case "pg-template":
		wtDB, _, _ := ResolveTarget(o)
		if shadowFor(o, wtDB) == "" {
			return nil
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
		name := shadowFor(o, wtDB)
		if name == "" {
			return nil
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
	path := shadowFor(o, sqliteDestPath(o.WorktreeRoot, o.Slug))
	if path == "" {
		return nil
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
// worktree's files already hold. A worktree never hydrated has only the former.
func ResetEnv(o Options, cfg *config.Config, masker *redact.Masker) (map[string]string, error) {
	_, _, value := ResolveTarget(o)
	env, err := envfile.Isolated(o.MainRepoRoot, o.WorktreeRoot, cfg, envfile.RewriteContext{WorktreeSlug: o.Slug, DBDatabase: value, MainEnv: o.MainEnv, DBServer: Server(o)}, masker)
	if err != nil {
		return nil, err
	}
	maps.Copy(env, o.WorktreeEnv)
	return env, nil
}

// runMigrateCmd runs migrate_cmd in the worktree, so it applies that branch's migrations.
func runMigrateCmd(o Options, dbName string) error {
	caller := o.CallerEnv
	if caller == nil {
		caller = os.Environ()
	}
	cmd := shell.Command(o.Config.MigrateCmd)
	cmd.Dir = o.WorktreeRoot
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
