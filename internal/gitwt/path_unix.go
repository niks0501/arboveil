//go:build !windows

package gitwt

import "path/filepath"

func realPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
