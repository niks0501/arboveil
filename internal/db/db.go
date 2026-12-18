package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/shell"
	"modernc.org/sqlite"
)

// Options configures database provisioning, reset, or teardown for one worktree.
type Options struct {
	CallerEnv    []string
	MainRepoRoot string
	WorktreeRoot string
	Project      string
	Slug         string
	Config       config.DatabaseConfig
	MainEnv      map[string]string
	WorktreeEnv  map[string]string
}

// Result describes the isolated database provisioned for a worktree.
type Result struct {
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
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			if e := os.Remove(expected + suffix); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
		return nil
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
	if opts.Config.GoldenPath != "" {
		if filepath.IsAbs(opts.Config.GoldenPath) {
			candidates = append(candidates, opts.Config.GoldenPath)
		} else {
			candidates = append(candidates, filepath.Join(opts.MainRepoRoot, filepath.FromSlash(opts.Config.GoldenPath)))
		}
	}
	envKey := opts.Config.EnvKey
	if envKey == "" {
		envKey = "DB_DATABASE"
	}
	if v := strings.TrimSpace(opts.MainEnv[envKey]); v != "" && v != ":memory:" {
		if filepath.IsAbs(v) {
			candidates = append(candidates, v)
		} else {
			candidates = append(candidates, filepath.Join(opts.MainRepoRoot, filepath.FromSlash(v)))
		}
	}
	candidates = append(candidates,
		filepath.Join(opts.MainRepoRoot, "database", "database.sqlite"),
		filepath.Join(opts.MainRepoRoot, "data", "app.sqlite"),
		filepath.Join(opts.MainRepoRoot, "dev.db"),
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

	srcDSN := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)", filepath.ToSlash(srcPath))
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

	dstURI := fmt.Sprintf("file:%s?_pragma=busy_timeout(10000)", filepath.ToSlash(stagePath))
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

func provisionSQLite(ctx context.Context, opts Options, forceReset bool) (*Result, error) {
	golden := resolveSQLiteGoldenPath(opts)
	dest := sqliteDestPath(opts.WorktreeRoot, opts.Slug)

	needsClone := forceReset
	if _, err := os.Stat(dest); os.IsNotExist(err) {
		needsClone = true
	}

	if needsClone {
		if err := SQLiteOnlineBackup(ctx, golden, dest); err != nil {
			return nil, err
		}
	}

	return &Result{
		Mode:       "sqlite-backup",
		DBName:     filepath.Base(dest),
		DBPath:     dest,
		GoldenPath: golden,
		EnvValue:   dest,
		Reset:      forceReset,
	}, nil
}

// --- PostgreSQL Golden Template Branching ---

func postgresAdminDSN(opts Options) (adminDSN string, baseDB string, err error) {
	raw := strings.TrimSpace(opts.Config.DSN)
	if raw == "" && opts.Config.EnvKey != "" {
		if v := strings.TrimSpace(opts.MainEnv[opts.Config.EnvKey]); strings.Contains(v, "://") {
			raw = v
		}
	}
	if raw == "" {
		raw = strings.TrimSpace(opts.MainEnv["DATABASE_URL"])
	}
	if raw != "" {
		u, uerr := url.Parse(raw)
		if uerr != nil {
			return "", "", aperr.Wrap(uerr, "PG_INVALID_DSN", "invalid PostgreSQL DSN", "check DATABASE_URL or [database].dsn")
		}
		baseDB = strings.TrimPrefix(u.Path, "/")
		if baseDB == "" {
			baseDB = opts.Project
		}
		adminU := *u
		adminU.Path = "/postgres"
		return adminU.String(), baseDB, nil
	}
	host := envOr(opts.MainEnv, "DB_HOST", "127.0.0.1")
	port := envOr(opts.MainEnv, "DB_PORT", "5432")
	user := envOr(opts.MainEnv, "DB_USERNAME", envOr(opts.MainEnv, "PGUSER", "postgres"))
	pass := envOr(opts.MainEnv, "DB_PASSWORD", envOr(opts.MainEnv, "PGPASSWORD", ""))
	baseDB = envOr(opts.MainEnv, opts.Config.EnvKey, opts.Project)

	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, pass),
		Host:     fmt.Sprintf("%s:%s", host, port),
		Path:     "/postgres",
		RawQuery: "sslmode=disable",
	}
	return u.String(), baseDB, nil
}

func provisionPostgres(ctx context.Context, opts Options, forceReset bool) (*Result, error) {
	adminDSN, baseDB, err := postgresAdminDSN(opts)
	if err != nil {
		return nil, err
	}
	wtDB := SanitizeDBName(baseDB, opts.Slug)
	if err := assertValidIdent(wtDB); err != nil {
		return nil, err
	}

	migHash := computeMigrationHash(opts.MainRepoRoot)
	tplDB := SanitizeDBName(baseDB, "tpl_"+migHash)
	if err := assertValidIdent(tplDB); err != nil {
		return nil, err
	}

	adminDB, err := sql.Open("pgx", adminDSN)
	if err != nil {
		return nil, aperr.Wrap(err, "PG_CONNECT_FAILED", fmt.Sprintf("failed to open PostgreSQL connection: %v", err), "verify PostgreSQL is running and run arboveil doctor --json")
	}
	defer adminDB.Close()

	if err := adminDB.PingContext(ctx); err != nil {
		return nil, aperr.Wrap(err, "PG_UNREACHABLE", fmt.Sprintf("cannot reach PostgreSQL server: %v", err), "start PostgreSQL or check [database].dsn")
	}

	// Serialize template creation and cloning via a Postgres advisory lock on a single connection
	// so concurrent hydrates never terminate or clone a half-migrated template database.
	lockConn, err := adminDB.Conn(ctx)
	if err != nil {
		return nil, aperr.Wrap(err, "PG_CONNECT_FAILED", fmt.Sprintf("failed to acquire PostgreSQL connection: %v", err), "verify PostgreSQL is running")
	}
	defer lockConn.Close()

	lockID := advisoryLockID(tplDB)
	if _, err := lockConn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return nil, aperr.Wrap(err, "PG_LOCK_FAILED", fmt.Sprintf("failed to acquire PostgreSQL template lock: %v", err), "retry command")
	}
	defer func() {
		_, _ = lockConn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)
	}()

	// Ensure golden template database exists: build under a temporary staging name and atomically
	// RENAME once migration completes so a crashed migration never leaves an empty reusable template.
	var tplExists int
	_ = lockConn.QueryRowContext(ctx, `SELECT 1 FROM pg_database WHERE datname = $1`, tplDB).Scan(&tplExists)
	if tplExists != 1 {
		var rb [4]byte
		_, _ = rand.Read(rb[:])
		stageDB := SanitizeDBName(baseDB, "stg_"+hex.EncodeToString(rb[:]))
		if err := assertValidIdent(stageDB); err != nil {
			return nil, err
		}
		if _, err := lockConn.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, stageDB)); err != nil {
			return nil, aperr.Wrap(err, "PG_TEMPLATE_CREATE_FAILED", fmt.Sprintf("failed to create staging template DB %s: %v", stageDB, err), "check PostgreSQL CREATEDB privilege")
		}
		if strings.TrimSpace(opts.Config.MigrateCmd) != "" {
			if merr := runMigrateCmd(opts.MainRepoRoot, opts.Config.MigrateCmd, opts.Config.EnvKey, stageDB, opts.MainEnv, opts.CallerEnv); merr != nil {
				_, _ = lockConn.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, stageDB)
				_, _ = lockConn.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, stageDB))
				return nil, aperr.Wrap(merr, "PG_TEMPLATE_MIGRATE_FAILED", fmt.Sprintf("failed to migrate template DB %s: %v", tplDB, merr), opts.Config.MigrateCmd)
			}
		}
		_, _ = lockConn.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, stageDB)
		if _, err := lockConn.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s"`, stageDB, tplDB)); err != nil {
			_, _ = lockConn.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, stageDB))
			return nil, aperr.Wrap(err, "PG_TEMPLATE_RENAME_FAILED", fmt.Sprintf("failed to finalize template DB %s: %v", tplDB, err), "retry command")
		}
	}

	// Check if worktree DB already exists.
	var wtExists int
	_ = lockConn.QueryRowContext(ctx, `SELECT 1 FROM pg_database WHERE datname = $1`, wtDB).Scan(&wtExists)
	if wtExists == 1 && !forceReset {
		return &Result{
			Mode:       "pg-template",
			DBName:     wtDB,
			TemplateDB: tplDB,
			EnvValue:   wtDB,
		}, nil
	}

	if wtExists == 1 && forceReset {
		if err := terminateAndDropPGConn(ctx, lockConn, wtDB); err != nil {
			return nil, err
		}
	}

	// Terminate idle connections on template DB so CREATE DATABASE ... WITH TEMPLATE succeeds cleanly.
	_, _ = lockConn.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, tplDB)

	if _, err := lockConn.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s" WITH TEMPLATE "%s"`, wtDB, tplDB)); err != nil {
		return nil, aperr.Wrap(err, "PG_CLONE_FAILED", fmt.Sprintf("CREATE DATABASE %s WITH TEMPLATE %s failed: %v", wtDB, tplDB, err), "arboveil db reset --json")
	}

	return &Result{
		Mode:       "pg-template",
		DBName:     wtDB,
		TemplateDB: tplDB,
		EnvValue:   wtDB,
		Reset:      forceReset,
	}, nil
}

func advisoryLockID(name string) int64 {
	h := sha256.Sum256([]byte("arboveil-pg-tpl:" + name))
	var id uint64
	for i := 0; i < 8; i++ {
		id = (id << 8) | uint64(h[i])
	}
	return int64(id)
}

func terminateAndDropPGConn(ctx context.Context, conn *sql.Conn, dbName string) error {
	_, _ = conn.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
	_, err := conn.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, dbName))
	return err
}

func dropPostgres(ctx context.Context, opts Options, dbName string) error {
	if err := assertValidIdent(dbName); err != nil {
		return err
	}
	adminDSN, _, err := postgresAdminDSN(opts)
	if err != nil {
		return err
	}
	adminDB, err := sql.Open("pgx", adminDSN)
	if err != nil {
		return err
	}
	defer adminDB.Close()
	return terminateAndDropPG(ctx, adminDB, dbName)
}

func terminateAndDropPG(ctx context.Context, adminDB *sql.DB, dbName string) error {
	_, _ = adminDB.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
	_, err := adminDB.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, dbName))
	return err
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
	_ = conn.QueryRowContext(ctx, `SELECT SCHEMA_NAME FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, wtDB).Scan(&existing)
	if existing != "" && !forceReset {
		return &Result{
			Mode:     opts.Config.Mode,
			DBName:   wtDB,
			EnvValue: wtDB,
		}, nil
	}

	if existing != "" && forceReset {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", wtDB)); err != nil {
			return nil, aperr.Wrap(err, "MYSQL_DROP_FAILED", fmt.Sprintf("failed to drop MySQL DB %s: %v", wtDB, err), "check MySQL DROP privilege")
		}
	}

	if _, err := conn.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci", wtDB)); err != nil {
		return nil, aperr.Wrap(err, "MYSQL_CREATE_FAILED", fmt.Sprintf("failed to create MySQL DB %s: %v", wtDB, err), "check MySQL CREATE privilege")
	}
	dropOnFail := func() {
		_, _ = conn.ExecContext(context.Background(), fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", wtDB))
	}

	if strings.TrimSpace(opts.Config.MigrateCmd) != "" {
		if merr := runMigrateCmd(opts.WorktreeRoot, opts.Config.MigrateCmd, opts.Config.EnvKey, wtDB, opts.WorktreeEnv, opts.CallerEnv); merr != nil {
			dropOnFail()
			return nil, aperr.Wrap(merr, "MYSQL_MIGRATE_FAILED", fmt.Sprintf("migrate_cmd failed for %s: %v", wtDB, merr), opts.Config.MigrateCmd)
		}
	} else if baseDB != "" && baseDB != wtDB && validIdentRe.MatchString(baseDB) {
		if cerr := cloneMySQLSchemaAndData(ctx, conn, baseDB, wtDB); cerr != nil {
			dropOnFail()
			return nil, aperr.Wrap(cerr, "MYSQL_CLONE_FAILED", fmt.Sprintf("failed to clone golden MySQL DB %s -> %s: %v", baseDB, wtDB, cerr), "configure migrate_cmd in arboveil.toml")
		}
	}

	return &Result{
		Mode:     opts.Config.Mode,
		DBName:   wtDB,
		EnvValue: wtDB,
		Reset:    forceReset,
	}, nil
}

// cloneMySQLSchemaAndData copies base tables, indexes, and rows on a single pinned sql.Conn so
// session-scoped SET FOREIGN_KEY_CHECKS = 0 applies to every statement.
// Limitation: CREATE TABLE LIKE omits foreign key constraints, views, and triggers; set migrate_cmd
// in arboveil.toml for full schema fidelity.
func cloneMySQLSchemaAndData(ctx context.Context, pool *sql.DB, srcDB, dstDB string) error {
	c, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()

	var srcExists string
	if err := c.QueryRowContext(ctx, `SELECT SCHEMA_NAME FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, srcDB).Scan(&srcExists); err != nil || srcExists == "" {
		return nil
	}
	rows, err := c.QueryContext(ctx, `SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_NAME`, srcDB)
	if err != nil {
		return err
	}
	var tables []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err == nil && validIdentRe.MatchString(t) {
			tables = append(tables, t)
		}
	}
	_ = rows.Close()

	if _, err := c.ExecContext(ctx, `SET FOREIGN_KEY_CHECKS = 0`); err != nil {
		return err
	}
	defer func() { _, _ = c.ExecContext(context.Background(), `SET FOREIGN_KEY_CHECKS = 1`) }()

	for _, t := range tables {
		if _, err := c.ExecContext(ctx, fmt.Sprintf("CREATE TABLE `%s`.`%s` LIKE `%s`.`%s`", dstDB, t, srcDB, t)); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, fmt.Sprintf("INSERT INTO `%s`.`%s` SELECT * FROM `%s`.`%s`", dstDB, t, srcDB, t)); err != nil {
			return err
		}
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
	_, err = conn.ExecContext(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	return err
}

func computeMigrationHash(repoRoot string) string {
	dirs := []string{
		filepath.Join(repoRoot, "database", "migrations"),
		filepath.Join(repoRoot, "migrations"),
		filepath.Join(repoRoot, "prisma", "migrations"),
	}
	h := sha256.New()
	var files []string
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			files = append(files, p)
			return nil
		})
	}
	sort.Strings(files)
	for _, f := range files {
		rel, _ := filepath.Rel(repoRoot, f)
		h.Write([]byte(filepath.ToSlash(rel)))
		if b, err := os.ReadFile(f); err == nil {
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
}

func buildMigrateEnv(envKey, dbName string, baseEnv map[string]string) map[string]string {
	return migrateEnv(envKey, dbName, baseEnv, os.Environ())
}
func migrateEnv(envKey, dbName string, baseEnv map[string]string, caller []string) map[string]string {
	envMap := make(map[string]string)
	for _, kv := range caller {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	for k, v := range baseEnv {
		envMap[k] = v
	}
	if envKey != "" {
		if existing, ok := envMap[envKey]; ok {
			if rewritten, rok := envfile.RewriteDatabaseURL(existing, dbName); rok {
				envMap[envKey] = rewritten
			} else {
				envMap[envKey] = dbName
			}
		} else {
			envMap[envKey] = dbName
		}
	}
	// Always rewrite URL-shaped DATABASE_URL so DATABASE_URL-driven migrators (Prisma, Drizzle, Rails)
	// target the staging template or isolated worktree DB rather than the main database.
	if dbURL, ok := envMap["DATABASE_URL"]; ok {
		if rewritten, rok := envfile.RewriteDatabaseURL(dbURL, dbName); rok {
			envMap["DATABASE_URL"] = rewritten
		}
	}
	if envKey != "DB_DATABASE" {
		if existing, ok := envMap["DB_DATABASE"]; !ok || !strings.Contains(existing, "://") {
			envMap["DB_DATABASE"] = dbName
		}
	}
	return envMap
}

func runMigrateCmd(dir, cmdStr, envKey, dbName string, baseEnv map[string]string, caller []string) error {
	if caller == nil {
		caller = os.Environ()
	}
	cmd := shell.Command(cmdStr)
	cmd.Dir = dir
	for k, v := range migrateEnv(envKey, dbName, baseEnv, caller) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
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
		return u.Host, nil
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
			return e
		}
		if p == "" {
			return os.ErrNotExist
		}
		driver = "sqlite"
		dsn = "file:" + filepath.ToSlash(p) + "?mode=ro"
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
