package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

func ident(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// SHOW CREATE qualifies references to other schemas. Rebind the golden
// qualifier, not matching text inside a literal, comment or longer identifier.
const sqlIdentifier = "(?:`(?:``|[^`])+`|[[:alnum:]_$]+)"

var sqlToken = regexp.MustCompile("(?s)'(?:''|\\\\.|[^'\\\\])*'|\"(?:\"\"|\\\\.|[^\"\\\\])*\"|/\\*.*?\\*/|(?:-- |#)[^\\n]*|" + sqlIdentifier + `(?:\s*\.\s*(?:` + sqlIdentifier + `|\*))+`)

func rebind(ddl, src, dst string) string {
	return sqlToken.ReplaceAllStringFunc(ddl, func(token string) string {
		// Consume the whole chain so a table named like the source schema
		// in other.shop.id cannot become a second match.
		for _, prefix := range []string{ident(src), src} {
			if len(token) > len(prefix) && strings.EqualFold(token[:len(prefix)], prefix) && strings.HasPrefix(strings.TrimSpace(token[len(prefix):]), ".") {
				return ident(dst) + token[len(prefix):]
			}
		}
		return token
	})
}

// MySQL DDL commits implicitly. Provision drops the entire unpublished copy
// on any error; all session settings belong to this one dedicated connection.
func cloneMySQLSchemaAndData(ctx context.Context, pool *sql.DB, src, dst string) error {
	c, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	exec := func(q string) error { _, e := c.ExecContext(ctx, q); return e }
	if err = exec("USE " + ident(dst)); err != nil {
		return err
	}
	rows, err := c.QueryContext(ctx, `SELECT TABLE_NAME,TABLE_TYPE FROM information_schema.tables WHERE table_schema=? ORDER BY table_name`, src)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tables, views []string
	for rows.Next() {
		var name, kind string
		if err = rows.Scan(&name, &kind); err != nil {
			return err
		}
		switch kind {
		case "BASE TABLE":
			tables = append(tables, name)
		case "VIEW":
			views = append(views, name)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = exec("SET FOREIGN_KEY_CHECKS=0"); err != nil {
		return err
	}
	defer c.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS=1")
	for _, name := range tables {
		from := ident(src) + "." + ident(name)
		var table, ddl string
		if err = c.QueryRowContext(ctx, "SHOW CREATE TABLE "+from).Scan(&table, &ddl); err != nil {
			return err
		}
		if err = exec(rebind(ddl, src, dst)); err != nil {
			return err
		}
		cols, err := c.QueryContext(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema=? AND table_name=? AND extra NOT LIKE '%VIRTUAL GENERATED%' AND extra NOT LIKE '%STORED GENERATED%' ORDER BY ordinal_position`, src, name)
		if err != nil {
			return err
		}
		var names []string
		for cols.Next() {
			var col string
			if err = cols.Scan(&col); err != nil {
				cols.Close()
				return err
			}
			names = append(names, ident(col))
		}
		if err = cols.Err(); err != nil {
			return err
		}
		list := strings.Join(names, ",")
		if err = exec("INSERT INTO " + ident(name) + " (" + list + ") SELECT " + list + " FROM " + from); err != nil {
			return err
		}
	}
	// Views can refer to later views. Each pass must resolve a dependency.
	for len(views) > 0 {
		var pending []string
		var last error
		for _, name := range views {
			var body, security, check string
			if err = c.QueryRowContext(ctx, `SELECT view_definition,security_type,check_option FROM information_schema.views WHERE table_schema=? AND table_name=?`, src, name).Scan(&body, &security, &check); err != nil {
				return err
			}
			q := "CREATE SQL SECURITY " + security + " VIEW " + ident(name) + " AS " + rebind(body, src, dst)
			if check != "NONE" {
				q += " WITH " + check + " CHECK OPTION"
			}
			if e := exec(q); e != nil {
				pending = append(pending, name)
				last = e
			}
		}
		if len(pending) == len(views) {
			return last
		}
		views = pending
	}
	// Installing triggers after the data copy avoids replaying seed side effects.
	triggers, err := c.QueryContext(ctx, `SELECT trigger_name, action_timing,event_manipulation,event_object_table,action_statement FROM information_schema.triggers WHERE trigger_schema=? ORDER BY event_object_table,action_timing,event_manipulation,action_order`, src)
	if err != nil {
		return err
	}
	defer triggers.Close()
	var statements []string
	for triggers.Next() {
		var name, timing, event, table, body string
		if err = triggers.Scan(&name, &timing, &event, &table, &body); err != nil {
			return err
		}
		statements = append(statements, fmt.Sprintf("CREATE TRIGGER %s %s %s ON %s FOR EACH ROW %s", ident(name), timing, event, ident(table), rebind(body, src, dst)))
	}
	if err = triggers.Err(); err != nil {
		return err
	}
	for _, q := range statements {
		if err = exec(q); err != nil {
			return err
		}
	}
	return nil
}
