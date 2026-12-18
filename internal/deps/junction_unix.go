//go:build !windows

package deps

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// CreateJunction creates a directory symlink on POSIX systems pointing to the immutable hash pool.
func CreateJunction(linkPath, targetPath string) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return err
	}
	return os.Symlink(absTarget, linkPath)
}

// IsJunction reports whether path is a symlink on POSIX.
func IsJunction(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return fi.Mode()&os.ModeSymlink != 0, nil
}

// ReadJunctionTarget returns the symlink target path.
func ReadJunctionTarget(path string) (string, error) {
	return os.Readlink(path)
}

// UnlinkJunctionSafe removes a symlink without ever traversing into its target.
func UnlinkJunctionSafe(path string) error {
	isJ, err := IsJunction(path)
	if err != nil {
		return err
	}
	if !isJ {
		return fmt.Errorf("refusing to unlink %s: not a symlink", path)
	}
	return os.Remove(path)
}

// SetReadOnlyTree removes write permissions across an immutable hash pool directory tree,
// skipping symlink entries so chmod never traverses or fails on relative links.
func SetReadOnlyTree(root string) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		return os.Chmod(p, info.Mode()&^0o222)
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Chmod(dirs[i], 0o555)
	}
	return nil
}

// ClearReadOnlyTree restores owner write bits so a pool directory can be purged cleanly,
// skipping symlink entries.
func ClearReadOnlyTree(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o755)
		} else {
			_ = os.Chmod(p, 0o644)
		}
		return nil
	})
}

// DetectFilesystem returns a coarse OS filesystem label for diagnostics.
func DetectFilesystem(path string) string {
	switch runtime.GOOS {
	case "darwin":
		return "APFS"
	case "linux":
		return "POSIX"
	default:
		return runtime.GOOS
	}
}

// TryCoWClone attempts native APFS clonefile (macOS) or Btrfs/XFS reflink (Linux).
func TryCoWClone(srcDir, dstDir string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(dstDir), 0o755); err != nil {
		return false, err
	}
	switch runtime.GOOS {
	case "darwin":
		cmd := exec.Command("cp", "-c", "-R", srcDir, dstDir)
		if err := cmd.Run(); err == nil {
			return true, nil
		}
	case "linux":
		cmd := exec.Command("cp", "--reflink=always", "-a", srcDir, dstDir)
		if err := cmd.Run(); err == nil {
			return true, nil
		}
	}
	_ = os.RemoveAll(dstDir)
	return false, nil
}
