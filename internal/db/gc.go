package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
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

// Derived is a template or staging database found on a server.
type Derived struct {
	Name     string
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
	rows, err := conn.QueryContext(ctx, `SELECT datname FROM pg_database ORDER BY datname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Derived
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if m := pattern.FindStringSubmatch(name); m != nil && name != base {
			out = append(out, Derived{Name: name, Template: m[1] == "tpl"})
		}
	}
	return out, rows.Err()
}

// DropDerived drops a template or staging database nothing is using, and says why when one is in use.
// With dryRun it only answers that.
func DropDerived(ctx context.Context, o Options, name string, dryRun bool) (busy string, err error) {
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

// Exists reports whether a MySQL database is there.
func Exists(ctx context.Context, o Options, name string) (bool, error) {
	dsn, _, err := mysqlAdminDSN(o)
	if err != nil {
		return false, err
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var count int
	err = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.SCHEMATA WHERE SCHEMA_NAME = ?`, name).Scan(&count)
	return count > 0, err
}
