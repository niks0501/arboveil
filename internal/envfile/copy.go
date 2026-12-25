package envfile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
)

// copySkipDirs are never searched for copy_files: they belong to dependency
// isolation, build output or arboveil, and searching them costs the most.
var copySkipDirs = []string{"node_modules", "vendor", ".venv", "venv", "target", ".arboveil"}

// CopiedFile is one gitignored file copied from the main checkout.
type CopiedFile struct {
	Path            string                  `json:"path"`
	BlockedLiveKeys []redact.LiveKeyFinding `json:"blocked_live_keys,omitempty"`
}

// CopyFiles copies the gitignored files of the main checkout that match
// env.copy_files into the worktree. A file the worktree already has is kept,
// files env isolation writes are left to it, and links are never followed.
func CopyFiles(ctx context.Context, mainRepoRoot, worktreeRoot string, cfg *config.Config, masker *redact.Masker) ([]CopiedFile, error) {
	if len(cfg.Env.CopyFiles) == 0 || gitwt.PathEqual(mainRepoRoot, worktreeRoot) {
		return nil, nil
	}
	files, err := gitwt.IgnoredMatching(ctx, mainRepoRoot, cfg.Env.CopyFiles, copySkipDirs)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	// os.Root keeps every access inside the two checkouts.
	src, err := os.OpenRoot(mainRepoRoot)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	dst, err := os.OpenRoot(worktreeRoot)
	if err != nil {
		return nil, err
	}
	defer dst.Close()

	var copied []CopiedFile
	for _, rel := range files {
		isolated := slices.ContainsFunc(cfg.Env.Files, func(f string) bool {
			return strings.EqualFold(path.Clean(filepath.ToSlash(f)), rel)
		})
		if isolated {
			continue
		}
		plain, err := plainPath(src, rel)
		if err != nil {
			return copied, err
		}
		// An existing destination, a link included, is the worktree's own.
		free, err := freePath(dst, rel)
		if err != nil {
			return copied, err
		}
		if !plain || !free {
			continue
		}
		result, ok, err := copyOne(src, dst, rel, cfg, masker)
		if err != nil {
			return copied, fmt.Errorf("copy %s: %w", rel, err)
		}
		if ok {
			copied = append(copied, result)
		}
	}
	return copied, nil
}

// plainPath reports a regular file reached through real directories only. A
// Windows junction is neither a directory nor a regular file here.
func plainPath(root *os.Root, rel string) (bool, error) {
	parts := strings.Split(rel, "/")
	for i := range parts {
		info, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if last := i == len(parts)-1; !last && !info.IsDir() || last && !info.Mode().IsRegular() {
			return false, nil
		}
	}
	return true, nil
}

// freePath reports that nothing is at rel and that only real directories lead there.
func freePath(root *os.Root, rel string) (bool, error) {
	parts := strings.Split(rel, "/")
	for i := range parts {
		info, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return false, nil
}

func isEnvCopy(rel string) bool {
	name := strings.ToLower(path.Base(rel))
	return strings.HasPrefix(name, ".env") || strings.HasSuffix(name, ".env")
}

func copyOne(src, dst *os.Root, rel string, cfg *config.Config, masker *redact.Masker) (CopiedFile, bool, error) {
	result := CopiedFile{Path: rel}
	name := filepath.FromSlash(rel)
	in, err := src.Open(name)
	if err != nil {
		return result, false, err
	}
	defer in.Close()
	// A second name for the same bytes can reach outside the repository.
	if !fileinput.SingleLink(in) {
		return result, false, nil
	}
	info, err := in.Stat()
	if err != nil {
		return result, false, err
	}
	var content io.Reader = in
	if isEnvCopy(rel) {
		b, err := io.ReadAll(in)
		if err != nil {
			return result, false, err
		}
		content = strings.NewReader(scrubEnv(string(b), rel, cfg, masker, &result))
	}
	if err := dst.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return result, false, err
	}
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()&0o755|0o600)
	if err != nil {
		return result, false, err
	}
	_, err = io.Copy(out, content)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		// A partial file would be kept as the worktree's own next time.
		_ = dst.Remove(name)
	}
	return result, err == nil, err
}

// scrubEnv blanks the live keys block_live_keys keeps out of worktrees.
func scrubEnv(data, rel string, cfg *config.Config, masker *redact.Masker, result *CopiedFile) string {
	doc := Parse(data)
	for _, k := range doc.Keys() {
		v, _ := doc.Get(k)
		if masker != nil {
			masker.AddEnv(k, v)
		}
		if pattern, blocked := blockedLiveKey(cfg, k, v); blocked {
			result.BlockedLiveKeys = append(result.BlockedLiveKeys, redact.LiveKeyFinding{File: rel, Key: k, Pattern: pattern, Masked: redact.MaskValue(v)})
			doc.Set(k, "")
		}
	}
	doc.blankShadowed(func(k, v string) bool {
		_, blocked := blockedLiveKey(cfg, k, v)
		return blocked
	})
	if cfg.Guard.BlockLiveKeys {
		doc.scrubNonValues()
	}
	return doc.Render()
}
