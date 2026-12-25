package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/envfile"
)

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
		// libpq lets the query name the database, over the path.
		for _, key := range []string{"database", "dbname"} {
			if v := u.Query().Get(key); v != "" {
				baseDB = v
			}
		}
		if baseDB == "" {
			baseDB = opts.Project
		}
		adminU := *u
		adminU.Path, adminU.RawPath = "/postgres", ""
		libpqURL(&adminU)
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

// libpqURL drops what only an ORM or Python driver reads; a server rejects such parameters.
func libpqURL(u *url.URL) {
	if envfile.DatabaseFamily(u.Scheme) != "postgres" {
		return
	}
	_, driver, _ := strings.Cut(u.Scheme, "+")
	u.Scheme = "postgres"
	q := u.Query()
	if ssl := q.Get("ssl"); driver != "" && ssl != "" && q.Get("sslmode") == "" {
		switch strings.ToLower(ssl) {
		case "false", "0":
			q.Set("sslmode", "disable")
		case "true", "1":
			q.Set("sslmode", "require")
		default:
			q.Set("sslmode", ssl)
		}
	}
	for _, k := range []string{"ssl", "dbname", "database", "schema", "connection_limit", "pool_timeout", "pgbouncer", "prepared_statement_cache_size"} {
		q.Del(k)
	}
	u.RawQuery = q.Encode()
}

func pgExists(ctx context.Context, conn *sql.Conn, name string) (bool, error) {
	var found bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&found)
	return found, err
}

func pgIdentity(ctx context.Context, conn *sql.Conn, name string) (string, bool, error) {
	var oid string
	err := conn.QueryRowContext(ctx, `SELECT oid::text FROM pg_database WHERE datname = $1`, name).Scan(&oid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return oid, err == nil, err
}

func recordCreated(ctx context.Context, conn *sql.Conn, opts Options, name string) error {
	oid, _, err := pgIdentity(ctx, conn, name)
	if err != nil {
		return err
	}
	// Unrecorded, it would be refused from now on and removed by nothing.
	if err := opts.created(name, oid); err != nil {
		_, derr := conn.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, name))
		return errors.Join(err, derr)
	}
	return nil
}

// pgStillOwned refuses a database put at name since it was recorded, which a long migration leaves
// time for. A name with nothing at it passes.
func pgStillOwned(ctx context.Context, conn *sql.Conn, opts Options, name string) error {
	oid, exists, err := pgIdentity(ctx, conn, name)
	if err != nil || !exists {
		return err
	}
	if ok, err := opts.owns(name, oid); err != nil || !ok {
		return errors.Join(taken("DB_NOT_OWNED", name), err)
	}
	return nil
}

// fileCopyClause asks for PostgreSQL 18's cloned-file copy where the server is set to make one.
func fileCopyClause(ctx context.Context, conn *sql.Conn) string {
	var version int
	var method string
	if conn.QueryRowContext(ctx, `SHOW server_version_num`).Scan(&version) != nil || version < 180000 {
		return ""
	}
	if conn.QueryRowContext(ctx, `SHOW file_copy_method`).Scan(&method) != nil || method != "clone" {
		return ""
	}
	return " STRATEGY = FILE_COPY"
}

func baseBusy(base string) error {
	return aperr.New("PG_BASE_BUSY",
		fmt.Sprintf("cannot copy PostgreSQL database %s while other sessions are connected to it", base),
		`stop the app or client connected to it, or set [database] template_source = "migrate" in arboveil.toml`)
}

// createDatabase creates name, empty or as a copy of from. The sessions of from are left alone.
func createDatabase(ctx context.Context, conn *sql.Conn, name, from string) error {
	query := fmt.Sprintf(`CREATE DATABASE "%s"`, name)
	if from != "" {
		query += fmt.Sprintf(` WITH TEMPLATE "%s"`, strings.ReplaceAll(from, `"`, `""`)) + fileCopyClause(ctx, conn)
	}
	_, err := conn.ExecContext(ctx, query)
	var pg *pgconn.PgError
	if from != "" && errors.As(err, &pg) && pg.Code == "55006" {
		return baseBusy(from)
	}
	return err
}

// buildPostgres makes target from a copy of from (empty for none) and migrate_cmd. It works under a
// staging name and renames at the end, so a crashed migration never leaves a half-built target.
func buildPostgres(ctx context.Context, conn *sql.Conn, opts Options, baseDB, from, target string, replace bool, hash *[32]byte) error {
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	stage := SanitizeDBName(baseDB, "stg_"+hex.EncodeToString(rb[:]))
	if err := assertValidIdent(stage); err != nil {
		return err
	}
	// The lock dies with this session, which is how gc tells a crashed build from a running one.
	lockID := advisoryLockID(stage)
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return aperr.Wrap(err, "PG_LOCK_FAILED", fmt.Sprintf("failed to acquire PostgreSQL staging lock: %v", err), "retry command")
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)
	}()
	if err := createDatabase(ctx, conn, stage, from); err != nil {
		var coded *aperr.Error
		if errors.As(err, &coded) {
			return err
		}
		return aperr.Wrap(err, "PG_TEMPLATE_CREATE_FAILED", fmt.Sprintf("failed to create staging database %s: %v", stage, err), "check PostgreSQL CREATEDB privilege")
	}
	made, _, err := pgIdentity(ctx, conn, stage)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if done {
			return
		}
		// The record stays only while the database may, for gc to find.
		now, exists, err := pgIdentity(context.Background(), conn, stage)
		if err != nil {
			return
		}
		if exists && now == made {
			if _, err := conn.ExecContext(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, stage)); err != nil {
				return
			}
		}
		if opts.Ledger != nil {
			_ = opts.Ledger.Forget(stage)
		}
	}()
	// Recorded before the migration, which is where a build is interrupted.
	if err := recordCreated(ctx, conn, opts, stage); err != nil {
		return err
	}
	if strings.TrimSpace(opts.Config.MigrateCmd) != "" {
		if merr := runMigrateCmd(opts, stage); merr != nil {
			return aperr.Wrap(merr, "PG_TEMPLATE_MIGRATE_FAILED", fmt.Sprintf("failed to migrate database %s: %v", target, merr), migrateFix)
		}
	}
	// migrate_cmd can replace even the database it was given.
	if now, _, err := pgIdentity(ctx, conn, stage); err != nil || now != made {
		return errors.Join(taken("DB_NOT_OWNED", stage), err)
	}
	if err := terminateBackends(ctx, conn, stage); err != nil {
		return err
	}
	// An edit during the build would leave the newer schema cached under the older inputs.
	if hash != nil {
		if now, err := inputHash(opts); err != nil || now != *hash {
			return errors.Join(aperr.New("PG_SCHEMA_CHANGED", "the worktree's migrations changed while the template was being built", "run the command again"), err)
		}
	}
	if replace {
		if err := pgStillOwned(ctx, conn, opts, target); err != nil {
			return err
		}
		if err := terminateAndDropPGConn(ctx, conn, target); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s"`, stage, target)); err != nil {
		return aperr.Wrap(err, "PG_TEMPLATE_RENAME_FAILED", fmt.Sprintf("failed to finalize database %s: %v", target, err), "retry command")
	}
	done = true
	if opts.Ledger != nil {
		if err := opts.Ledger.Forget(stage); err != nil {
			return err
		}
	}
	return recordCreated(ctx, conn, opts, target)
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

	hash, err := inputHash(opts)
	if err != nil {
		return nil, aperr.Wrap(err, "PG_SCHEMA_UNREADABLE", fmt.Sprintf("cannot read the worktree's migrations: %v", err), "check [database] schema_paths and the migration directories")
	}
	tplDB := SanitizeDBName(baseDB, "tpl_"+hex.EncodeToString(hash[:4]))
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

	res := &Result{Mode: "pg-template", DBName: wtDB, EnvValue: wtDB}
	oid, wtExists, err := pgIdentity(ctx, lockConn, wtDB)
	if err != nil {
		return nil, err
	}
	// The name is computed from the branch, so whatever already has it may be anyone's.
	if wtExists {
		if ok, err := opts.owns(wtDB, oid); err != nil || !ok {
			return nil, errors.Join(taken("DB_NOT_OWNED", wtDB), err)
		}
	}
	if err := ensurePostgresShadow(ctx, lockConn, opts, wtDB); err != nil {
		return nil, err
	}
	// An existing clone is reused as it is, so nothing is built for it.
	if wtExists && !forceReset {
		return res, nil
	}
	res.Reset = forceReset
	// Recorded only once the database is made, and under the template's lock, so a failure keeps the
	// old lineage and no collection sees the template used but unpinned.
	built := func(template string) (*Result, error) {
		if opts.Ledger != nil {
			if err := opts.Ledger.Built(template); err != nil {
				return nil, err
			}
		}
		res.TemplateDB = template
		return res, nil
	}

	// A copy of the main database is made fresh each time: a cached one would hold stale data.
	source := opts.Config.TemplateSource
	useBase := source == "base" || source != "migrate" && strings.TrimSpace(opts.Config.MigrateCmd) == ""
	if useBase && baseDB != wtDB {
		found, err := pgExists(ctx, lockConn, baseDB)
		if err != nil {
			return nil, err
		}
		if !found && source == "base" {
			return nil, aperr.New("PG_BASE_MISSING", fmt.Sprintf("PostgreSQL database %s does not exist", baseDB),
				`create it, or set [database] template_source = "migrate" in arboveil.toml`)
		}
		if found {
			if err := clonePostgresBase(ctx, lockConn, opts, baseDB, wtDB, wtExists); err != nil {
				return nil, err
			}
			return built("")
		}
	}

	identity, tplExists, err := pgIdentity(ctx, lockConn, tplDB)
	if err != nil {
		return nil, err
	}
	if !tplExists {
		if err := buildPostgres(ctx, lockConn, opts, baseDB, "", tplDB, false, &hash); err != nil {
			return nil, err
		}
	} else if ours, err := opts.owns(tplDB, identity); err != nil {
		return nil, err
	} else if !ours {
		// A database that only has the template's name is someone else's: it is neither copied nor
		// disconnected, and this worktree's database is built by itself.
		if err := buildPostgres(ctx, lockConn, opts, baseDB, "", wtDB, wtExists, nil); err != nil {
			return nil, err
		}
		return built("")
	}

	if wtExists {
		if err := pgStillOwned(ctx, lockConn, opts, wtDB); err != nil {
			return nil, err
		}
		if err := terminateAndDropPGConn(ctx, lockConn, wtDB); err != nil {
			return nil, err
		}
	}
	// End sessions on the template DB and wait for them to exit before CREATE DATABASE ... WITH TEMPLATE.
	if err := terminateBackends(ctx, lockConn, tplDB); err != nil {
		return nil, err
	}
	if err := createDatabase(ctx, lockConn, wtDB, tplDB); err != nil {
		return nil, aperr.Wrap(err, "PG_CLONE_FAILED", fmt.Sprintf("CREATE DATABASE %s WITH TEMPLATE %s failed: %v", wtDB, tplDB, err), "arboveil db reset --json")
	}
	if err := recordCreated(ctx, lockConn, opts, wtDB); err != nil {
		return nil, err
	}
	return built(tplDB)
}

// clonePostgresBase copies the main database under a staging name, then applies the branch's migrations.
// The old clone is replaced only once that has worked. Sessions on the main database belong to the
// developer's running app, so they are never ended.
func clonePostgresBase(ctx context.Context, conn *sql.Conn, opts Options, baseDB, wtDB string, replace bool) error {
	return buildPostgres(ctx, conn, opts, baseDB, baseDB, wtDB, replace, nil)
}

func ensurePostgresShadow(ctx context.Context, conn *sql.Conn, opts Options, wtDB string) error {
	name, err := shadowFor(opts, wtDB)
	if name == "" {
		return err
	}
	oid, found, err := pgIdentity(ctx, conn, name)
	if err != nil {
		return err
	}
	if found {
		if ok, err := opts.owns(name, oid); err != nil || !ok {
			return errors.Join(shadowTaken(name), err)
		}
		return nil
	}
	if err := createDatabase(ctx, conn, name, ""); err != nil {
		return aperr.Wrap(err, "PG_SHADOW_CREATE_FAILED", fmt.Sprintf("failed to create shadow database %s: %v", name, err), "check PostgreSQL CREATEDB privilege")
	}
	return recordCreated(ctx, conn, opts, name)
}

func advisoryLockID(name string) int64 {
	h := sha256.Sum256([]byte("arboveil-pg-tpl:" + name))
	var id uint64
	for i := 0; i < 8; i++ {
		id = (id << 8) | uint64(h[i])
	}
	return int64(id)
}

// terminateBackends ends every other session on dbName and waits until they have exited.
// pg_terminate_backend only signals a backend, and ALTER DATABASE ... RENAME and CREATE DATABASE ... WITH TEMPLATE
// fail while any session is still attached, so the caller must not continue until the count reaches zero.
func terminateBackends(ctx context.Context, conn *sql.Conn, dbName string) error {
	if _, err := conn.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var remaining int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName).Scan(&remaining); err != nil {
			return err
		}
		if remaining == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return aperr.New("PG_TERMINATE_TIMEOUT", fmt.Sprintf("%d sessions still attached to PostgreSQL database %s", remaining, dbName), "close other connections to the database and retry")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// DROP DATABASE ... WITH (FORCE) ends attached sessions itself, so drops need no separate terminate step.
func terminateAndDropPGConn(ctx context.Context, conn *sql.Conn, dbName string) error {
	_, err := conn.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, dbName))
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
	conn, err := adminDB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// What arboveil cannot show it made stays, whatever a lease calls it.
	for _, name := range []string{dbName, envfile.ShadowName(dbName)} {
		oid, found, err := pgIdentity(ctx, conn, name)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if ok, err := opts.owns(name, oid); err != nil {
			return err
		} else if !ok {
			opts.kept(name)
			continue
		}
		if err := terminateAndDropPGConn(ctx, conn, name); err != nil {
			return err
		}
		if err := opts.Ledger.Forget(name); err != nil {
			return err
		}
	}
	return nil
}
