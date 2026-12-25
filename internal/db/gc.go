package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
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

var ErrDroppedStillRecorded = errors.New("the database was dropped but its record remains")

// DropDerived drops a recorded template or staging database nothing is using, and says why when it does
// not. unused is asked again, and a dropped database's record retired, under the database's lock: a
// hydrate waiting on it records what it creates next. With dryRun it only answers.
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
	if _, err = conn.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, name)); err != nil {
		return "", err
	}
	if err := o.Ledger.Forget(name); err != nil {
		return "", fmt.Errorf("%w: %w", ErrDroppedStillRecorded, err)
	}
	return "", nil
}

// DropSpare drops a MySQL spare and its shadow, returning the names whose DROP the server accepted.
func DropSpare(ctx context.Context, o Options, name string) ([]string, error) {
	if !strings.Contains(name, "_av_") {
		return nil, nil
	}
	return dropMySQL(ctx, o, name)
}

// SpareState lists what dropping a MySQL spare would remove, the spare and its shadow when arboveil
// made it, and reports whether either has sessions. An error means that cannot be told, so the caller
// leaves both.
func SpareState(ctx context.Context, o Options, name string) (drops []string, busy bool, err error) {
	dsn, _, err := mysqlAdminDSN(o)
	if err != nil {
		return nil, false, err
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, false, err
	}
	defer conn.Close()
	// A name without the marker is its own shadow name.
	for _, candidate := range slices.Compact([]string{name, envfile.ShadowName(name)}) {
		found, err := mysqlExists(ctx, conn, candidate)
		if err != nil {
			return nil, false, err
		}
		if found && candidate != name {
			if found, err = o.owns(candidate, ""); err != nil {
				return nil, false, err
			}
		}
		if found {
			drops = append(drops, candidate)
		}
	}
	if len(drops) == 0 {
		return nil, false, nil
	}
	// Without PROCESS the list silently leaves out other accounts' sessions.
	var visible int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.USER_PRIVILEGES WHERE PRIVILEGE_TYPE = 'PROCESS' AND GRANTEE = CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', 1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(), '@', -1)))`).Scan(&visible); err != nil {
		return drops, false, err
	}
	if visible == 0 {
		return drops, false, errors.New("the account lacks the PROCESS privilege")
	}
	var sessions int
	err = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.PROCESSLIST WHERE DB IN (?,?) AND ID <> CONNECTION_ID()`, name, envfile.ShadowName(name)).Scan(&sessions)
	return drops, sessions > 0, err
}
