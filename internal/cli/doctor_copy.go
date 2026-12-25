package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// worktreeIncludeFile is the list other worktree tools read to copy ignored files.
const worktreeIncludeFile = ".worktreeinclude"

// copyFileChecks suggests env.copy_files to a repository that keeps a
// .worktreeinclude, and reports patterns that reach a file env isolation owns.
func copyFileChecks(ctx context.Context, mainRoot string, cfg *config.Config) []checkItem {
	var include []string
	b, err := os.ReadFile(filepath.Join(mainRoot, worktreeIncludeFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []checkItem{{Name: "copy_files", Status: "warn", Message: err.Error()}}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			include = append(include, line)
		}
	}

	var checks []checkItem
	if len(include) > 0 && len(cfg.Env.CopyFiles) == 0 {
		quoted := make([]string, len(include))
		for i, p := range include {
			quoted[i] = fmt.Sprintf("%q", p)
		}
		checks = append(checks, checkItem{
			Name:    "worktreeinclude",
			Status:  "warn",
			Message: worktreeIncludeFile + " is present, but Arboveil copies only what [env] copy_files lists",
			Fix:     "add copy_files = [" + strings.Join(quoted, ", ") + "] under [env] in arboveil.toml",
		})
	}

	var owned []string
	for _, f := range cfg.Env.Files {
		owned = append(owned, path.Clean(filepath.ToSlash(f)))
	}
	for _, source := range []struct {
		name     string
		patterns []string
	}{{worktreeIncludeFile, include}, {"env.copy_files", cfg.Env.CopyFiles}} {
		matched, err := gitwt.IgnoredMatching(ctx, mainRoot, source.patterns, []string{"node_modules", "vendor", ".venv", "venv", "target", ".arboveil"})
		if err != nil {
			checks = append(checks, checkItem{Name: "copy_files", Status: "warn", Message: err.Error()})
			continue
		}
		matched = slices.DeleteFunc(matched, func(p string) bool { return !slices.Contains(owned, p) })
		if len(matched) > 0 {
			checks = append(checks, checkItem{
				Name:   "copy_files_collision",
				Status: "warn",
				Message: fmt.Sprintf("%s matches %s, which [env] files isolates; a raw copy would share the main checkout's values, so Arboveil isolates it instead",
					source.name, strings.Join(matched, ", ")),
				Fix: "narrow the pattern in " + source.name,
			})
		}
	}
	return checks
}

// linkIgnoreChecks reports dependency links git would offer to commit. A rule
// written "name/" matches a directory but not a link standing in for one.
func linkIgnoreChecks(ctx context.Context, worktree string, cfg *config.Config) []checkItem {
	var exposed []string
	for _, rel := range cfg.Deps.Paths {
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		info, err := os.Lstat(filepath.Join(worktree, filepath.FromSlash(rel)))
		if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			continue
		}
		cmd := exec.CommandContext(ctx, "git", "check-ignore", "-q", "--", rel)
		cmd.Dir = worktree
		var exit *exec.ExitError
		if errors.As(cmd.Run(), &exit) && exit.ExitCode() == 1 {
			exposed = append(exposed, rel)
		}
	}
	if len(exposed) == 0 {
		return nil
	}
	return []checkItem{{
		Name:    "gitignore_links",
		Status:  "warn",
		Message: fmt.Sprintf("git does not ignore the dependency link(s) %s; a .gitignore rule ending in / matches only directories", strings.Join(exposed, ", ")),
		Fix:     "remove the trailing slash from the matching .gitignore rule",
	}}
}
