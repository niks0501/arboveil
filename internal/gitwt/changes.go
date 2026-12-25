package gitwt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// MaxChangedFiles bounds the paths kept per checkout, so that one large change
// costs the daemon little memory.
const MaxChangedFiles = 500

// Changes is how one checkout differs from the base branch.
type Changes struct {
	Dirty         bool
	Ahead, Behind int
	// Files are the paths changed by commits since the base or not committed
	// yet, sorted and capped at MaxChangedFiles.
	Files []string
}

// BaseBranch names the branch other checkouts of a repository are compared
// with: main or master, else whatever the main checkout has.
func BaseBranch(mainRepo string) string {
	info, err := Detect(mainRepo)
	if err != nil {
		return ""
	}
	packed, _ := os.ReadFile(filepath.Join(info.GitCommonDir, "packed-refs"))
	for _, name := range []string{"main", "master"} {
		if _, err := os.Stat(filepath.Join(info.GitCommonDir, "refs", "heads", name)); err == nil ||
			bytes.Contains(append(packed, '\n'), []byte(" refs/heads/"+name+"\n")) {
			return name
		}
	}
	if head, err := Detect(info.MainRepoPath); err == nil && head.Branch != "HEAD" {
		return head.Branch
	}
	return ""
}

// ReadChanges compares a checkout with base without writing to the repository:
// no index refresh and no objects. An empty base, as for the main checkout,
// reports uncommitted work only.
func ReadChanges(ctx context.Context, dir, base string) (Changes, error) {
	var c Changes
	// The repository's status.showUntrackedFiles decides whether untracked files
	// count. A new directory is one "?? dir/" entry by default, so it is read
	// again to name the files that sibling checkouts are compared by.
	status, err := gitOutput(ctx, dir, "status", "--porcelain", "-z")
	if err != nil {
		return c, err
	}
	if untrackedDir(status) {
		if status, err = gitOutput(ctx, dir, "status", "--porcelain", "-z", "--untracked-files=all"); err != nil {
			return c, err
		}
	}
	files := map[string]bool{}
	entries := strings.Split(status, "\x00")
	for i := 0; i < len(entries); i++ {
		if len(entries[i]) < 4 {
			continue
		}
		c.Dirty = true
		code, path := entries[i][:2], entries[i][3:]
		files[path] = true
		// A rename or copy is followed by the path it came from.
		if strings.ContainsAny(code, "RC") && i+1 < len(entries) {
			i++
			files[entries[i]] = true
		}
	}
	if base != "" {
		// Both fail on an unborn branch, which has no commits to compare.
		if counts, err := gitOutput(ctx, dir, "rev-list", "--left-right", "--count", "refs/heads/"+base+"...HEAD", "--"); err == nil {
			if behind, ahead, ok := strings.Cut(strings.TrimSpace(counts), "\t"); ok {
				c.Behind, _ = strconv.Atoi(behind)
				c.Ahead, _ = strconv.Atoi(ahead)
			}
		}
		if c.Ahead > 0 {
			diff, err := gitOutput(ctx, dir, "diff", "--name-only", "-z", "--no-renames", "refs/heads/"+base+"...HEAD", "--")
			if err != nil {
				return c, err
			}
			for _, path := range strings.Split(diff, "\x00") {
				if path != "" {
					files[path] = true
				}
			}
		}
	}
	for path := range files {
		c.Files = append(c.Files, path)
	}
	slices.Sort(c.Files)
	if len(c.Files) > MaxChangedFiles {
		c.Files = slices.Clip(c.Files[:MaxChangedFiles])
	}
	return c, nil
}

// untrackedDir reports whether NUL-separated porcelain status folds untracked
// files into a directory entry.
func untrackedDir(status string) bool {
	return slices.ContainsFunc(strings.Split(status, "\x00"), func(entry string) bool {
		return strings.HasPrefix(entry, "?? ") && strings.HasSuffix(entry, "/")
	})
}

// gitOutput is runGitContext for NUL-separated output, whose first entry may
// open with a space that trimming would eat.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
