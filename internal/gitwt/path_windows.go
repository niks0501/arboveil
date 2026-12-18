package gitwt

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// EvalSymlinks stats every parent on Windows. The opened handle resolves all reparse points in one lookup.
func realPath(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return filepath.EvalSymlinks(path)
	}
	defer f.Close()
	var buf [1024]uint16
	n, e := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	if e != nil || n >= uint32(len(buf)) {
		return filepath.EvalSymlinks(path)
	}
	p := windows.UTF16ToString(buf[:n])
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(p, `\\?\`), nil
}
