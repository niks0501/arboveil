package envfile

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/niks0501/arboveil/internal/redisdb"
)

// DatabaseKeys are the variables that can name a database besides the configured env_key.
// A migration or app reading one that still names the main database would write to it.
var DatabaseKeys = []string{"DATABASE_URL", "DIRECT_URL", "SHADOW_DATABASE_URL", "GOOSE_DBSTRING", "SQLALCHEMY_DATABASE_URI", "PGDATABASE"}

// DatabaseFamily names the server family of a URL scheme, ignoring a +driver sub-scheme.
func DatabaseFamily(scheme string) string {
	base, _, _ := strings.Cut(strings.ToLower(scheme), "+")
	switch base {
	case "postgres", "postgresql":
		return "postgres"
	case "mysql", "mysql2", "mariadb":
		return "mysql"
	case "sqlite", "sqlite3", "file":
		return "sqlite"
	}
	return ""
}

// splitSQLiteURL separates a SQLite URI into its scheme prefix, file path and query.
func splitSQLiteURL(raw string) (prefix, path, query string, ok bool) {
	scheme, rest, found := strings.Cut(strings.TrimSpace(raw), ":")
	if !found || DatabaseFamily(scheme) != "sqlite" {
		return "", "", "", false
	}
	prefix = scheme + ":"
	// sqlite:///x is relative x and sqlite:////x is absolute /x, while file:///x is absolute /x.
	slashes := "//"
	if !strings.EqualFold(scheme, "file") && strings.HasPrefix(rest, "///") {
		slashes = "///"
	}
	if strings.HasPrefix(rest, slashes) {
		prefix, rest = prefix+slashes, rest[len(slashes):]
	}
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest, query = rest[:i], rest[i:]
	}
	if rest == "" || strings.Contains(rest, ":memory:") || strings.Contains(query, "mode=memory") {
		return "", "", "", false
	}
	return prefix, rest, query, true
}

// SQLitePath returns the file a SQLite URI names.
func SQLitePath(raw string) (string, bool) {
	_, path, _, ok := splitSQLiteURL(raw)
	if !ok {
		return "", false
	}
	if decoded, err := url.PathUnescape(path); err == nil {
		path = decoded
	}
	// file:///C:/x leaves a slash before the drive letter.
	if len(path) > 2 && path[0] == '/' && filepath.VolumeName(path[1:]) != "" {
		path = path[1:]
	}
	return filepath.FromSlash(path), true
}

// RewriteDatabaseURL replaces only the database a URL-shaped DSN names, preserving scheme, credentials,
// host, port and query. For a SQLite URI the replacement is the path of the clone.
func RewriteDatabaseURL(raw, newDBName string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || newDBName == "" {
		return raw, false
	}
	if prefix, old, query, ok := splitSQLiteURL(trimmed); ok {
		if !filepath.IsAbs(newDBName) {
			return raw, false
		}
		// A path may hold characters a URI reads as its query or an escape.
		path := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(newDBName))
		// file:///C:/x keeps its empty authority; without that slash the drive reads as a host.
		if strings.HasSuffix(prefix, "//") && strings.HasPrefix(old, "/") && !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		return prefix + path + query, true
	}
	if !strings.Contains(trimmed, "://") {
		return raw, false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return raw, false
	}
	if f := DatabaseFamily(u.Scheme); f != "postgres" && f != "mysql" {
		return raw, false
	}
	u.Path, u.RawPath = "/"+strings.TrimPrefix(newDBName, "/"), ""
	// libpq lets a dbname parameter override the path.
	if DatabaseFamily(u.Scheme) == "postgres" && u.Query().Has("dbname") {
		u.RawQuery = strings.Join(slices.DeleteFunc(strings.Split(u.RawQuery, "&"), func(param string) bool {
			key, _, _ := strings.Cut(param, "=")
			return key == "dbname"
		}), "&")
	}
	return u.String(), true
}

func modeFamily(mode string) string {
	switch mode {
	case "pg-template":
		return "postgres"
	case "mysql", "mysql-pool", "mysql-schema":
		return "mysql"
	case "sqlite-backup":
		return "sqlite"
	}
	return ""
}

func urlMatchesDBMode(raw, mode string) bool {
	scheme, _, ok := strings.Cut(strings.TrimSpace(raw), ":")
	return ok && modeFamily(mode) != "" && DatabaseFamily(scheme) == modeFamily(mode)
}

// ShadowName names the throwaway database that stands in for SHADOW_DATABASE_URL. No slug starts with
// an underscore, so no worktree's own database can have this name.
func ShadowName(db string) string {
	if filepath.IsAbs(db) {
		ext := filepath.Ext(db)
		return strings.TrimSuffix(db, ext) + ".shadow" + ext
	}
	name := strings.Replace(db, "_av_", "_av__sh_", 1)
	if len(name) > 63 {
		h := sha256.Sum256([]byte(name))
		name = name[:54] + "_" + hex.EncodeToString(h[:4])
	}
	return name
}

var keywordDBName = regexp.MustCompile(`(^|\s)dbname\s*=\s*('[^']*'|\S+)`)

// sameServer reports whether the shadow URL is on the server the worktree's database is on,
// the only place a shadow database can be created for it.
func sameServer(shadow string, env map[string]string, envKey, mode string) bool {
	port := map[string]string{"postgres": "5432", "mysql": "3306"}[modeFamily(mode)]
	address := func(raw string) string {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			return ""
		}
		p := u.Port()
		if p == "" {
			p = port
		}
		return RedisEndpoint(u.Hostname(), p)
	}
	for _, key := range []string{envKey, "DATABASE_URL"} {
		if v := env[key]; strings.Contains(v, "://") && urlMatchesDBMode(v, mode) {
			return redisdb.SameServer(address(shadow), address(v))
		}
	}
	host, p := env["DB_HOST"], env["DB_PORT"]
	if host == "" {
		host = "127.0.0.1"
	}
	if p == "" {
		p = port
	}
	return redisdb.SameServer(address(shadow), RedisEndpoint(host, p))
}

// IsolatedDatabaseVars returns the variables present in env that must change to reach target instead.
// main holds the main checkout's merged settings, which name the server a shadow URL is compared with.
// env_key is left to the caller, which sets it even when it is absent.
func IsolatedDatabaseVars(env, main map[string]string, envKey, mode, target string) map[string]string {
	out := map[string]string{}
	for _, key := range DatabaseKeys {
		value := env[key]
		if strings.TrimSpace(value) == "" || key == envKey {
			continue
		}
		switch {
		case key == "PGDATABASE":
			if modeFamily(mode) == "postgres" {
				out[key] = target
			}
		case key == "SHADOW_DATABASE_URL":
			// Prisma empties this database, so it must never be the worktree's own.
			if urlMatchesDBMode(value, mode) && (mode == "sqlite-backup" || sameServer(value, main, envKey, mode)) {
				if v, ok := RewriteDatabaseURL(value, ShadowName(target)); ok {
					out[key] = v
				}
			}
		case urlMatchesDBMode(value, mode):
			if v, ok := RewriteDatabaseURL(value, target); ok {
				out[key] = v
			}
		case key == "GOOSE_DBSTRING":
			if v, ok := rewriteGoose(value, mode, target); ok {
				out[key] = v
			}
		}
	}
	return out
}

// ChildDatabaseVars returns what a process started for a worktree must be given so that nothing it
// inherits still names the main database.
func ChildDatabaseVars(env, main map[string]string, envKey, mode, target string) map[string]string {
	out := IsolatedDatabaseVars(env, main, envKey, mode, target)
	if v := env["DB_DATABASE"]; v != "" && envKey != "DB_DATABASE" {
		if rewritten, ok := RewriteDatabaseURL(v, target); ok {
			out["DB_DATABASE"] = rewritten
		} else {
			out["DB_DATABASE"] = target
		}
	}
	return out
}

// rewriteGoose handles the driver-native connection strings goose takes besides URLs.
func rewriteGoose(value, mode, target string) (string, bool) {
	if strings.Contains(value, "://") {
		return "", false
	}
	switch modeFamily(mode) {
	case "postgres":
		if keywordDBName.MatchString(value) {
			return keywordDBName.ReplaceAllString(value, "${1}dbname="+target), true
		}
	case "mysql":
		if cfg, err := mysql.ParseDSN(value); err == nil && cfg.DBName != "" {
			cfg.DBName = target
			return cfg.FormatDSN(), true
		}
	case "sqlite":
		// The path may carry driver options after a ?.
		path, query, found := strings.Cut(value, "?")
		if !strings.ContainsAny(path, "=@") {
			if found {
				target += "?" + query
			}
			return target, true
		}
	}
	return "", false
}
