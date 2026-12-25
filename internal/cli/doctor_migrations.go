package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/niks0501/arboveil/internal/gitwt"
)

// migrationDir is the migration directory a changed file belongs to, or "".
// Alembic keeps its revisions in "versions".
func migrationDir(file string) string {
	parts := strings.Split(file, "/")
	for i, part := range parts[:len(parts)-1] {
		switch strings.ToLower(part) {
		case "migrations", "migrate", "drizzle":
			// Alembic's "migrations/versions" is the finer of the two.
			if i+2 < len(parts) && parts[i+1] == "versions" {
				return strings.Join(parts[:i+2], "/")
			}
			return strings.Join(parts[:i+1], "/")
		case "versions":
			if strings.HasSuffix(file, ".py") {
				return strings.Join(parts[:i+1], "/")
			}
		}
	}
	return ""
}

var (
	alembicRevision = regexp.MustCompile(`(?m)^revision\s*(?::[^=\n]*)?=\s*["']([^"'\n]+)["']`)
	alembicDown     = regexp.MustCompile(`(?m)^down_revision\s*(?::[^=\n]*)?=\s*(\([^)]*\)|\[[^\]]*\]|[^\n]*)`)
	quoted          = regexp.MustCompile(`["']([^"'\n]+)["']`)
)

// alembicRevisions adds the revisions under dir, and what each follows.
func alembicRevisions(dir string, all, followed map[string]bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || path.Ext(entry.Name()) != ".py" {
			continue
		}
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if err != nil {
			continue
		}
		rev := alembicRevision.FindSubmatch(b)
		down := alembicDown.FindSubmatch(b)
		if rev == nil || down == nil {
			continue
		}
		all[string(rev[1])] = true
		for _, m := range quoted.FindAllSubmatch(down[1], -1) {
			followed[string(m[1])] = true
		}
	}
}

// migrationChecks warns when several checkouts add to one migration directory,
// which Git merges cleanly and the migration tool may not. It names checkouts
// and counts, never the untrusted paths.
func migrationChecks(ctx context.Context, root string) []checkItem {
	if root == "" {
		return nil
	}
	entries, err := gitwt.ListWorktrees(root)
	if err != nil || len(entries) < 2 {
		return nil
	}
	base := gitwt.BaseBranch(root)
	changed := map[string][]string{} // migration directory -> checkouts changing it
	var checkouts []string
	for i, e := range entries {
		if e.Prunable {
			continue
		}
		info, err := gitwt.Detect(e.Path)
		if err != nil {
			continue
		}
		checkouts = append(checkouts, e.Path)
		against := base
		if i == 0 {
			against = "" // the main checkout: only its uncommitted work is its own
		}
		c, err := gitwt.ReadChanges(ctx, e.Path, against)
		if err != nil {
			continue
		}
		for _, file := range c.Files {
			if dir := migrationDir(file); dir != "" && !slices.Contains(changed[dir], info.Slug) {
				changed[dir] = append(changed[dir], info.Slug)
			}
		}
	}

	var checks []checkItem
	for _, dir := range slices.Sorted(maps.Keys(changed)) {
		if slugs := changed[dir]; len(slugs) > 1 {
			checks = append(checks, checkItem{Name: "parallel_migrations", Status: "warn", Message: fmt.Sprintf(
				"%d checkouts change the same migration directory (%s); merge one and recreate the others' migrations on top of it.",
				len(slugs), strings.Join(slugs, ", "))})
		}
		all, followed := map[string]bool{}, map[string]bool{}
		for _, checkout := range checkouts {
			alembicRevisions(filepath.Join(checkout, filepath.FromSlash(dir)), all, followed)
		}
		heads := 0
		for rev := range all {
			if !followed[rev] {
				heads++
			}
		}
		if heads > 1 {
			checks = append(checks, checkItem{Name: "parallel_alembic_heads", Status: "warn", Message: fmt.Sprintf(
				"Alembic revisions across checkouts have %d heads; merging them needs alembic merge or a new down_revision.", heads)})
		}
	}
	return checks
}
