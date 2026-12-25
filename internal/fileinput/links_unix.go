//go:build unix

package fileinput

import (
	"os"
	"syscall"
)

// SingleLink reports a file with one name that is not a link to another.
func SingleLink(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
