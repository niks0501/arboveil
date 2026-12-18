package gitwt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
)

// Info describes the current git worktree and its main repository root.
type Info struct {
	WorktreePath string `json:"worktree_path"`
	MainRepoPath string `json:"main_repo_path"`
	GitCommonDir string `json:"git_common_dir"`
	Branch       string `json:"branch"`
	Slug         string `json:"slug"`
	IsMain       bool   `json:"is_main"`
	Dirty        bool   `json:"dirty"`
}

// WorktreeEntry is one entry from `git worktree list --porcelain`.
type WorktreeEntry struct {
	Path     string `json:"path"`
	HEAD     string `json:"head"`
	Branch   string `json:"branch"`
	Bare     bool   `json:"bare"`
	Detached bool   `json:"detached"`
	Prunable bool   `json:"prunable"`
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// NormalizePath cleans and normalizes a filesystem path for consistent map/DB keys across Windows and POSIX.
func NormalizePath(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		p = eval
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		// Standardize drive letter to uppercase so C:\foo and c:\foo match in SQLite keys.
		if len(p) >= 2 && p[1] == ':' {
			p = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return p
}

// PathEqual compares two normalized paths case-insensitively on Windows.
func PathEqual(a, b string) bool {
	na := NormalizePath(a)
	nb := NormalizePath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}

// Slug converts a branch or directory name into a DNS-safe RFC 1123 label (<= 48 chars).
func Slug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.TrimPrefix(s, "refs/heads/")
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "wt"
	}
	if len(s) > 40 {
		h := sha256.Sum256([]byte(name))
		s = strings.TrimRight(s[:32], "-") + "-" + hex.EncodeToString(h[:3])
	}
	return s
}

// WorktreeSlug computes a deterministic DNS-safe slug unique to a worktree path and branch.
func WorktreeSlug(worktreePath, branch string) string {
	base := branch
	if base == "" || base == "HEAD" {
		base = filepath.Base(worktreePath)
	}
	s := Slug(base)
	// Append a short deterministic hash of the normalized path so two detached worktrees or similarly named dirs never collide.
	h := sha256.Sum256([]byte(strings.ToLower(NormalizePath(worktreePath))))
	suffix := hex.EncodeToString(h[:2])
	if len(s) > 36 {
		s = strings.TrimRight(s[:36], "-")
	}
	return s + "-" + suffix
}

// Detect inspects the git worktree containing cwd.
func Detect(cwd string) (*Info, error) {
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, aperr.Wrap(err, "CWD_ERROR", "failed to resolve current working directory", "cd <repo-path>")
		}
	}
	// Combine rev-parse lookups into one git invocation to keep warm hydration under 200ms on Windows.
	// In a freshly initialized repository with no commits yet, --abbrev-ref HEAD fails; fall back cleanly to HEAD.
	out, err := runGit(cwd, "rev-parse", "--show-toplevel", "--git-common-dir", "--abbrev-ref", "HEAD")
	if err != nil {
		out, err = runGit(cwd, "rev-parse", "--show-toplevel", "--git-common-dir")
		if err != nil {
			return nil, aperr.Wrap(err, "NOT_A_GIT_REPO", "current directory is not inside a git repository or worktree", "git init")
		}
	}
	parts := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	if len(parts) < 2 {
		return nil, aperr.New("GIT_REVPARSE_FAILED", "unexpected git rev-parse output", "git status")
	}
	top := strings.TrimSpace(parts[0])
	commonDir := strings.TrimSpace(parts[1])
	branch := "HEAD"
	if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
		branch = strings.TrimSpace(parts[2])
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(cwd, commonDir)
	}
	commonDir = NormalizePath(commonDir)
	top = NormalizePath(top)

	// Main repository root is the parent of .git (when commonDir ends in .git); otherwise fall back to first worktree entry.
	mainRepo := filepath.Dir(commonDir)
	if !strings.EqualFold(filepath.Base(commonDir), ".git") {
		if wts, lerr := ListWorktrees(top); lerr == nil && len(wts) > 0 {
			mainRepo = NormalizePath(wts[0].Path)
		} else {
			mainRepo = top
		}
	}

	return &Info{
		WorktreePath: top,
		MainRepoPath: NormalizePath(mainRepo),
		GitCommonDir: commonDir,
		Branch:       branch,
		Slug:         WorktreeSlug(top, branch),
		IsMain:       PathEqual(top, mainRepo),
		Dirty:        false,
	}, nil
}

// IsDirty reports whether the git worktree at dir has uncommitted changes.
func IsDirty(dir string) bool {
	statusOut, err := runGit(dir, "status", "--porcelain")
	if err != nil {
		return false
	}
	return strings.TrimSpace(statusOut) != ""
}

// ListWorktrees parses `git worktree list --porcelain` for a repository.
func ListWorktrees(repoPath string) ([]WorktreeEntry, error) {
	out, err := runGit(repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, aperr.Wrap(err, "GIT_WORKTREE_LIST_FAILED", "failed to list git worktrees", "git worktree list")
	}
	return ParseWorktreePorcelain(out), nil
}

// ParseWorktreePorcelain parses the porcelain output of `git worktree list --porcelain`.
func ParseWorktreePorcelain(out string) []WorktreeEntry {
	var entries []WorktreeEntry
	var cur *WorktreeEntry
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			if cur != nil {
				entries = append(entries, *cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			if cur != nil {
				entries = append(entries, *cur)
			}
			cur = &WorktreeEntry{
				Path: NormalizePath(strings.TrimPrefix(line, "worktree ")),
			}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.HEAD = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case strings.HasPrefix(line, "prunable"):
			cur.Prunable = true
		}
	}
	if cur != nil {
		entries = append(entries, *cur)
	}
	return entries
}

// IsBranchMerged checks if a branch is merged into the default branch (main or master) if available.
func IsBranchMerged(repoPath, branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "main" || branch == "master" {
		return false
	}
	for _, base := range []string{"main", "master"} {
		out, err := runGit(repoPath, "branch", "--merged", base)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "*"))
			name = strings.TrimSpace(strings.TrimPrefix(name, "+"))
			if name == branch {
				return true
			}
		}
	}
	return false
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
