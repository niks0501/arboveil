package db

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// schemaSources are where the common migration tools keep what shapes a database.
var schemaSources = []string{
	"database/migrations", "database/seeders", "database/schema", "migrations", "prisma", "drizzle",
	"alembic", "db/migrate", "db/schema.rb", "db/structure.sql", "supabase/migrations", "schema.sql",
}

// generated reports files that change when a command runs and do not describe the schema.
func generated(name string) bool {
	for _, sidecar := range []string{"-wal", "-shm", "-journal"} {
		name = strings.TrimSuffix(name, sidecar)
	}
	switch filepath.Ext(name) {
	case ".pyc", ".db", ".sqlite", ".sqlite3":
		return true
	}
	return false
}

// commandWords splits a command at unquoted spaces, so a quoted script path stays whole. Backslashes are
// left alone: Windows paths use them.
func commandWords(command string) []string {
	var words []string
	var word strings.Builder
	var quote rune
	for _, r := range command + " " {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case unicode.IsSpace(r):
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
		default:
			word.WriteRune(r)
		}
	}
	// An unclosed quote still names what follows it.
	if word.Len() > 0 {
		words = append(words, strings.TrimSpace(word.String()))
	}
	return words
}

// inputHash identifies the database one worktree's files and settings would build. Paths are relative,
// so worktrees with identical inputs share a template.
func inputHash(o Options) ([32]byte, error) {
	var key [32]byte
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q", o.Config.MigrateCmd, o.Config.EnvKey, o.Config.TemplateSource)
	sources := append(append([]string{}, schemaSources...), o.Config.SchemaPaths...)
	words := commandWords(o.Config.MigrateCmd)
	for i, path := range words {
		// A redirect's target is the command's own output, which would differ after every build.
		if i > 0 && strings.HasSuffix(words[i-1], ">") {
			continue
		}
		if filepath.IsLocal(path) && !strings.HasPrefix(path, "-") && !generated(path) {
			if info, e := os.Lstat(filepath.Join(o.WorktreeRoot, path)); e == nil && !info.IsDir() {
				sources = append(sources, path)
			}
		}
	}
	for _, source := range sources {
		root := filepath.Join(o.WorktreeRoot, filepath.FromSlash(source))
		e := filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
			if path == root && os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.IsDir() {
				if d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			if generated(d.Name()) {
				return nil
			}
			// A linked file is read through; skipping anything unreadable would leave a stale template in use.
			if info, e := os.Stat(path); e != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("unsupported migration source %s", path)
			}
			rel, e := filepath.Rel(o.WorktreeRoot, path)
			if e != nil {
				return e
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			fmt.Fprintf(h, "%q:%x", filepath.ToSlash(rel), sha256.Sum256(b))
			return nil
		})
		if e != nil {
			return key, e
		}
	}
	copy(key[:], h.Sum(nil))
	return key, nil
}
