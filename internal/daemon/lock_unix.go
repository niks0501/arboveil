//go:build !windows

package daemon

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockWriter(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
