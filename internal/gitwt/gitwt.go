package gitwt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"sync/atomic"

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
	if eval, err := realPath(p); err == nil {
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
	return slugForPath(NormalizePath(worktreePath), branch)
}

func slugForPath(worktreePath, branch string) string {
	base := branch
	if base == "" || base == "HEAD" {
		base = filepath.Base(worktreePath)
	}
	s := Slug(base)
	// Append a short deterministic hash of the normalized path so two detached worktrees or similarly named dirs never collide.
	h := sha256.Sum256([]byte(strings.ToLower(worktreePath)))
	suffix := hex.EncodeToString(h[:2])
	if len(s) > 36 {
		s = strings.TrimRight(s[:36], "-")
	}
	return s + "-" + suffix
}

// Keep one immutable hot checkout. Recheck its Git pointers, HEAD and loose ref on
// every hit; a branch switch, move, prune or packed ref falls back to a fresh read.
type checkout struct {
	top   string
	info  Info
	files [4]fileStamp
}
type fileStamp struct {
	path           string
	size, modified int64
}

var recent atomic.Pointer[checkout]

func (c *checkout) current() bool {
	for _, f := range c.files {
		fi, e := os.Stat(f.path)
		if e != nil || fi.Size() != f.size || fi.ModTime().UnixNano() != f.modified {
			return false
		}
	}
	return true
}

func remember(top, dir string, info Info) {
	if info.IsMain || info.Branch == "HEAD" || top != info.WorktreePath {
		return
	}
	c := &checkout{top: top, info: info}
	for i, p := range []string{filepath.Join(top, ".git"), filepath.Join(dir, "commondir"), filepath.Join(dir, "HEAD"), filepath.Join(info.GitCommonDir, "refs", "heads", info.Branch)} {
		fi, e := os.Stat(p)
		if e != nil {
			return
		}
		c.files[i] = fileStamp{p, fi.Size(), fi.ModTime().UnixNano()}
	}
	recent.Store(c)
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
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		return detectWithGit(cwd)
	}
	info, err := detectFastPath(cwd)
	if err != nil {
		if aperr.From(err).Code == "NOT_A_GIT_REPO" {
			return nil, err
		}
		return detectWithGit(cwd)
	}
	return info, nil
}

// DetectFast runs only the direct filesystem metadata reader without falling back to the git CLI.
func DetectFast(cwd string) (*Info, error) {
	return detectFastPath(cwd)
}

// DetectCLI resolves the worktree strictly through the git CLI.
func DetectCLI(cwd string) (*Info, error) {
	return detectWithGit(cwd)
}

// GitVersion returns the installed git CLI version string (or empty if unavailable).
func GitVersion() string {
	out, err := runGit(".", "--version")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func hasNonLooseRefStorage(commonDir string) bool {
	if fi, err := os.Stat(filepath.Join(commonDir, "reftable")); err == nil && fi.IsDir() {
		return true
	}
	if b, err := os.ReadFile(filepath.Join(commonDir, "config")); err == nil {
		lower := strings.ToLower(string(b))
		if strings.Contains(lower, "refstorage") && strings.Contains(lower, "reftable") {
			return true
		}
	}
	return false
}

func detectFastPath(cwd string) (*Info, error) {
	top, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	if c := recent.Load(); c != nil && c.top == top && c.current() {
		info := c.info
		return &info, nil
	}
	for {
		marker := filepath.Join(top, ".git")
		fi, e := os.Stat(marker)
		if e == nil {
			dir := marker
			if !fi.IsDir() {
				dir, err = pointer(marker, "gitdir: ")
				if err != nil {
					return nil, err
				}
			}
			common := dir
			if !fi.IsDir() {
				common, err = pointer(filepath.Join(dir, "commondir"), "")
				if os.IsNotExist(err) {
					common = dir
				} else if err != nil {
					return nil, err
				}
			}
			if hasNonLooseRefStorage(common) {
				return nil, aperr.New("GIT_CONTRACT_DRIFT", "non-loose ref storage detected (reftable); falling back to git CLI", "git status")
			}
			branch, err := readHeadBranch(dir, common)
			if err != nil {
				return nil, err
			}
			original := top
			top = NormalizePath(top)
			main := top
			if common != dir {
				main = NormalizePath(filepath.Dir(common))
				if !strings.EqualFold(filepath.Base(common), ".git") {
					return nil, aperr.New("GIT_CONTRACT_DRIFT", "non-standard git common dir; falling back to git CLI", "git status")
				}
				common = filepath.Join(main, ".git")
			} else if fi.IsDir() {
				common = filepath.Join(top, ".git")
			}
			info := Info{WorktreePath: top, MainRepoPath: main, GitCommonDir: common, Branch: branch, Slug: slugForPath(top, branch), IsMain: common == dir || fi.IsDir() || top == main}
			remember(original, dir, info)
			return &info, nil
		}
		if !os.IsNotExist(e) {
			return nil, e
		}
		parent := filepath.Dir(top)
		if parent == top {
			break
		}
		top = parent
	}
	return nil, aperr.New("NOT_A_GIT_REPO", "current directory is not inside a git repository or worktree", "git init")
}

func detectWithGit(cwd string) (*Info, error) {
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
		if wts, lerr := listWithGit(cwd); lerr == nil && len(wts) > 0 {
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

func pointer(path, prefix string) (string, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), prefix)
	if !ok || v == "" {
		return "", aperr.New("INVALID_GIT_POINTER", "invalid Git metadata: "+path, "git worktree repair")
	}
	if !filepath.IsAbs(v) {
		v = filepath.Join(filepath.Dir(path), v)
	}
	return filepath.Clean(v), nil
}

// IsDirty reports whether the git worktree at dir has uncommitted changes.
func IsDirty(ctx context.Context, dir string) (bool, error) {
	// A read-only check must not take index.lock, which would make the user's own Git commands in that worktree fail.
	statusOut, err := runGitContext(ctx, dir, "--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(statusOut) != "", nil
}

// ListWorktrees reads registered paths, falling back to Git for nonstandard layouts.
func ListWorktrees(repoPath string) ([]WorktreeEntry, error) {
	info, e := detectFastPath(repoPath)
	if e == nil && strings.EqualFold(filepath.Base(info.GitCommonDir), ".git") {
		mainBranch, herr := readHeadBranch(info.GitCommonDir, info.GitCommonDir)
		if herr != nil {
			return listWithGit(repoPath)
		}
		entries := []WorktreeEntry{{
			Path:     info.MainRepoPath,
			Branch:   mainBranch,
			Detached: mainBranch == "HEAD",
		}}
		root := filepath.Join(info.GitCommonDir, "worktrees")
		dirs, err := os.ReadDir(root)
		if err != nil && !os.IsNotExist(err) {
			return listWithGit(repoPath)
		}
		for _, dir := range dirs {
			if !dir.IsDir() {
				continue
			}
			adminDir := filepath.Join(root, dir.Name())
			marker, err := pointer(filepath.Join(adminDir, "gitdir"), "")
			if err != nil {
				return listWithGit(repoPath)
			}
			wtPath := NormalizePath(filepath.Dir(marker))
			branch, _ := readHeadBranch(adminDir, info.GitCommonDir)
			_, statErr := os.Stat(wtPath)
			entries = append(entries, WorktreeEntry{
				Path:     wtPath,
				Branch:   branch,
				Detached: branch == "HEAD",
				Prunable: os.IsNotExist(statErr),
			})
		}
		return entries, nil
	}
	return listWithGit(repoPath)
}

func readHeadBranch(dir, common string) (string, error) {
	head, err := os.ReadFile(filepath.Join(dir, "HEAD"))
	if err != nil {
		return "", err
	}
	branch := "HEAD"
	if ref, ok := strings.CutPrefix(strings.TrimSpace(string(head)), "ref: "); ok && strings.HasPrefix(ref, "refs/heads/") && filepath.IsLocal(ref) {
		if _, e := os.Stat(filepath.Join(common, ref)); e == nil {
			branch = strings.TrimPrefix(ref, "refs/heads/")
		} else if packed, e := os.ReadFile(filepath.Join(common, "packed-refs")); e == nil {
			for _, line := range strings.Split(string(packed), "\n") {
				if strings.HasSuffix(strings.TrimSpace(line), " "+ref) {
					branch = strings.TrimPrefix(ref, "refs/heads/")
					break
				}
			}
		}
	}
	return branch, nil
}

// FindWorktree resolves a linked or main worktree in repoPath by branch name, path, or slug.
func FindWorktree(repoPath, target string) (*Info, error) {
	info, err := Detect(repoPath)
	if err != nil {
		return nil, err
	}
	entries, err := ListWorktrees(repoPath)
	if err != nil {
		return nil, err
	}
	branchTarget := strings.TrimPrefix(strings.TrimSpace(target), "refs/heads/")
	targetSlug := Slug(branchTarget)

	var slugMatch *WorktreeEntry
	for i := range entries {
		e := &entries[i]
		if e.Branch != "" && e.Branch != "HEAD" && e.Branch == branchTarget {
			return entryToInfo(info, *e), nil
		}
		if PathEqual(e.Path, target) {
			return entryToInfo(info, *e), nil
		}
		if WorktreeSlug(e.Path, e.Branch) == target || (e.Branch != "" && e.Branch != "HEAD" && Slug(e.Branch) == targetSlug) {
			if slugMatch == nil {
				slugMatch = e
			}
		}
	}
	if slugMatch != nil {
		return entryToInfo(info, *slugMatch), nil
	}
	return nil, aperr.New("WORKTREE_NOT_FOUND", fmt.Sprintf("no worktree found for %q", target), "arboveil ls --json")
}

func entryToInfo(repoInfo *Info, e WorktreeEntry) *Info {
	return &Info{
		WorktreePath: NormalizePath(e.Path),
		MainRepoPath: repoInfo.MainRepoPath,
		GitCommonDir: repoInfo.GitCommonDir,
		Branch:       e.Branch,
		Slug:         WorktreeSlug(e.Path, e.Branch),
		IsMain:       PathEqual(e.Path, repoInfo.MainRepoPath),
	}
}

// HasLocalBranch reports whether refs/heads/<branch> exists in repoPath.
func HasLocalBranch(ctx context.Context, repoPath, branch string) bool {
	ok, _ := hasLocalBranch(ctx, repoPath, branch)
	return ok
}

func hasLocalBranch(ctx context.Context, repoPath, branch string) (bool, error) {
	_, err := runGitContext(ctx, repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	// git show-ref --verify exits 1 when the ref is absent and 128 on repository or command failure.
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// CreateWorktree creates a git worktree at wtPath for branch (creating branch from baseRef if absent).
func CreateWorktree(ctx context.Context, mainRepoPath, branch, wtPath, baseRef string) (*Info, error) {
	if HasLocalBranch(ctx, mainRepoPath, branch) {
		if baseRef != "" {
			return nil, aperr.New("BRANCH_ALREADY_EXISTS",
				fmt.Sprintf("branch %q already exists locally; omit --base to check it out", branch),
				fmt.Sprintf("arboveil wt new %s", branch))
		}
		if _, err := runGitContext(ctx, mainRepoPath, "worktree", "add", wtPath, branch); err != nil {
			return nil, aperr.Wrap(err, "WORKTREE_CREATE_FAILED", fmt.Sprintf("failed to create worktree for %q: %v", branch, err), "git worktree list")
		}
	} else {
		args := []string{"worktree", "add", "-b", branch, wtPath}
		if baseRef != "" {
			args = append(args, baseRef)
		} else if remote := "origin/" + branch; hasRef(ctx, mainRepoPath, "refs/remotes/"+remote) {
			// A branch someone else pushed is continued, not restarted from HEAD.
			args = []string{"worktree", "add", "--track", "-b", branch, wtPath, remote}
		}
		if _, err := runGitContext(ctx, mainRepoPath, args...); err != nil {
			return nil, aperr.Wrap(err, "WORKTREE_CREATE_FAILED", fmt.Sprintf("failed to create worktree for %q: %v", branch, err), "git worktree list")
		}
	}
	return Detect(wtPath)
}

func hasRef(ctx context.Context, repoPath, ref string) bool {
	_, err := runGitContext(ctx, repoPath, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

// HasUnpushedCommits reports whether the worktree HEAD has commits not pushed to an upstream/remote (or unmerged into main/master when no remote exists).
func HasUnpushedCommits(ctx context.Context, worktreePath, branch string) (bool, error) {
	if _, err := runGitContext(ctx, worktreePath, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); err == nil {
		return revListHasCommits(ctx, worktreePath, "@{u}..HEAD")
	}

	remotes, err := runGitContext(ctx, worktreePath, "remote")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(remotes) != "" {
		return revListHasCommits(ctx, worktreePath, "HEAD", "--not", "--remotes")
	}

	for _, base := range []string{"main", "master"} {
		if branch != base {
			exists, err := hasLocalBranch(ctx, worktreePath, base)
			if err != nil {
				return false, err
			}
			if exists {
				return revListHasCommits(ctx, worktreePath, base+"..HEAD")
			}
		}
	}
	if branch != "" && branch != "HEAD" {
		return revListHasCommits(ctx, worktreePath, "HEAD", "--not", "--exclude=refs/heads/"+branch, "--branches")
	}
	return revListHasCommits(ctx, worktreePath, "HEAD", "--not", "--branches")
}

func revListHasCommits(ctx context.Context, worktreePath string, revArgs ...string) (bool, error) {
	args := append([]string{"rev-list", "--count"}, revArgs...)
	out, err := runGitContext(ctx, worktreePath, args...)
	if err != nil {
		return false, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return false, fmt.Errorf("unexpected git rev-list count %q: %w", strings.TrimSpace(out), err)
	}
	return n > 0, nil
}

// RemoveWorktree removes the git worktree at wtPath.
func RemoveWorktree(ctx context.Context, mainRepoPath, wtPath string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, wtPath)
	if _, err := runGitContext(ctx, mainRepoPath, args...); err != nil {
		return aperr.Wrap(err, "WORKTREE_REMOVE_FAILED", fmt.Sprintf("failed to remove git worktree %s: %v", wtPath, err), "arboveil wt rm --force")
	}
	return nil
}
func listWithGit(repoPath string) ([]WorktreeEntry, error) {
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
func IsBranchMerged(ctx context.Context, repoPath, branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "main" || branch == "master" {
		return false
	}
	for _, base := range []string{"main", "master"} {
		out, err := runGitContext(ctx, repoPath, "branch", "--merged", base)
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
	return runGitContext(context.Background(), dir, args...)
}

func runGitContext(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// MissingAdmin distinguishes a stale .git pointer from a replacement checkout or a transient read failure.
func MissingAdmin(root, main string) bool {
	dir, e := pointer(filepath.Join(root, ".git"), "gitdir: ")
	if e != nil || !PathEqual(filepath.Dir(dir), filepath.Join(main, ".git", "worktrees")) {
		return false
	}
	_, e = os.Stat(dir)
	return os.IsNotExist(e)
}

// IgnoredMatching lists untracked files under root that match patterns, with
// .gitignore syntax, and that the repository itself ignores. Folders named in
// skip are never searched, at any depth.
func IgnoredMatching(ctx context.Context, root string, patterns, skip []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	args := []string{"ls-files", "-z", "--others", "--ignored"}
	for _, p := range patterns {
		args = append(args, "--exclude="+p)
	}
	args = append(args, "--", ".")
	for _, dir := range skip {
		args = append(args, ":(exclude,glob)**/"+dir+"/**")
	}
	list := exec.CommandContext(ctx, "git", args...)
	list.Dir = root
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var matched bytes.Buffer
	for _, p := range bytes.Split(out, []byte{0}) {
		// A trailing slash is a nested repository, not a file.
		if len(p) > 0 && p[len(p)-1] != '/' {
			matched.Write(p)
			matched.WriteByte(0)
		}
	}
	if matched.Len() == 0 {
		return nil, nil
	}
	check := exec.CommandContext(ctx, "git", "check-ignore", "-z", "--stdin")
	check.Dir = root
	check.Stdin = &matched
	ignored, err := check.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}
	return strings.FieldsFunc(string(ignored), func(r rune) bool { return r == 0 }), nil
}

// IsMergedWork reports a branch that has commits of its own and whose tip is in
// main, master or the origin default branch as last fetched. A branch with no
// commit of its own is also "merged" to Git, but its work has not started.
// Squash and rebase merges leave no such trace and are not detected.
func IsMergedWork(ctx context.Context, repoPath, branch string) bool {
	if branch == "" || branch == "HEAD" || branch == "main" || branch == "master" {
		return false
	}
	log, err := runGitContext(ctx, repoPath, "log", "-g", "--format=%gs", "refs/heads/"+branch, "--")
	if err != nil {
		return false
	}
	own := false
	for _, subject := range strings.Split(log, "\n") {
		own = own || strings.HasPrefix(subject, "commit") || strings.HasPrefix(subject, "cherry-pick")
	}
	if !own {
		return false
	}
	for _, base := range []string{"refs/heads/main", "refs/heads/master", "refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, err := runGitContext(ctx, repoPath, "merge-base", "--is-ancestor", "refs/heads/"+branch, base); err == nil {
			return true
		}
	}
	return false
}
