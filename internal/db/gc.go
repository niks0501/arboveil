package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/envfile"
)

// BaseName is the main database whose name every derived database of o starts from.
func BaseName(o Options) (string, error) {
	var base string
	var err error
	switch o.Config.Mode {
	case "pg-template":
		_, base, err = postgresAdminDSN(o)
	case "mysql", "mysql-schema", "mysql-pool":
		_, base, err = mysqlAdminDSN(o)
	}
	return base, err
}

// Derived is a database on a server that is named like a template or staging build. The name does not
// show who created it; the ledger does.
type Derived struct {
	Name     string
	Identity string
	Template bool
}

// ListDerived returns the PostgreSQL databases that carry base's marker and are named exactly as
// arboveil names templates and staging builds.
func ListDerived(ctx context.Context, o Options) ([]Derived, error) {
	if o.Config.Mode != "pg-template" {
		return nil, nil
	}
	dsn, base, err := postgresAdminDSN(o)
	if err != nil {
		return nil, err
	}
	// A long base is cut short and a hash closes the name.
	sample := SanitizeDBName(base, "tpl_00000000")
	prefix, rest, found := strings.Cut(sample, "_av_tpl_")
	if !found {
		return nil, fmt.Errorf("cannot derive template names for %s", base)
	}
	long := ""
	if len(rest) > len("00000000") {
		long = "_[0-9a-f]{8}"
	}
	pattern := regexp.MustCompile("^" + regexp.QuoteMeta(prefix) + "_av_(tpl|stg)_[0-9a-f]{8}" + long + "$")
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT datname, oid::text FROM pg_database ORDER BY datname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Derived
	for rows.Next() {
		var name, identity string
		if err := rows.Scan(&name, &identity); err != nil {
			return nil, err
		}
		if m := pattern.FindStringSubmatch(name); m != nil && name != base {
			out = append(out, Derived{Name: name, Identity: identity, Template: m[1] == "tpl"})
		}
	}
	return out, rows.Err()
}

// DropDerived drops a recorded template or staging database nothing is using, and says why when it does
// not. unused is asked again under the database's lock. With dryRun it only answers.
func DropDerived(ctx context.Context, o Options, found Derived, unused func() (bool, error), dryRun bool) (busy string, err error) {
	name := found.Name
	if err := assertValidIdent(name); err != nil {
		return "", err
	}
	dsn, base, err := postgresAdminDSN(o)
	if err != nil {
		return "", err
	}
	if !strings.Contains(name, "_av_") || name == base {
		return "", aperr.New("DB_NOT_OWNED", "refusing to drop a database arboveil did not derive", "drop it yourself if it is unused")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return "", err
	}
	defer pool.Close()
	conn, err := pool.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	lockID := advisoryLockID(name)
	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&locked); err != nil {
		return "", err
	}
	if !locked {
		return "a hydrate is using it", nil
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)
	}()
	identity, there, err := pgIdentity(ctx, conn, name)
	if err != nil || !there {
		return "it is no longer there", err
	}
	if ok, err := o.owns(name, identity); err != nil || !ok {
		return "arboveil has no record of creating it", err
	}
	if ok, err := unused(); err != nil || !ok {
		return "a worktree has used it since", err
	}
	var sessions int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, name).Scan(&sessions); err != nil {
		return "", err
	}
	if sessions > 0 {
		return "it has open sessions", nil
	}
	if dryRun {
		return "", nil
	}
	_, err = conn.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, name))
	return "", err
}

// SpareState reports whether a MySQL database is there and whether it or its shadow has sessions. An
// error means that cannot be told, so the caller leaves both.
func SpareState(ctx context.Context, o Options, name string) (found, busy bool, err error) {
	dsn, _, err := mysqlAdminDSN(o)
	if err != nil {
		return false, false, err
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return false, false, err
	}
	defer conn.Close()
	if found, err = mysqlExists(ctx, conn, name); err != nil {
		return false, false, err
	}
	shadowFound, err := mysqlExists(ctx, conn, envfile.ShadowName(name))
	if err != nil || !found && !shadowFound {
		return found, false, err
	}
	// Without PROCESS the list silently leaves out other accounts' sessions.
	var visible int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.USER_PRIVILEGES WHERE PRIVILEGE_TYPE = 'PROCESS' AND GRANTEE = CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', 1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', -1)))`).Scan(&visible); err != nil {
		return found, false, err
	}
	if visible == 0 {
		return found, false, errors.New("the account lacks the PROCESS privilege")
	}
	var sessions int
	err = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.PROCESSLIST WHERE DB IN (?,?) AND ID <> CONNECTION_ID()`, name, envfile.ShadowName(name)).Scan(&sessions)
	return found, sessions > 0, err
}
