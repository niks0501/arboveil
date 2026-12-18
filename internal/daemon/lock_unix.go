//go:build !windows

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func lockWriter(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

func waitShutdown(ctx context.Context, meta Meta, home string, send func() error) error {
	if err := send(); err != nil {
		return err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	f, e := os.OpenFile(filepath.Join(home, "writer.lock"), os.O_RDWR, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	for {
		current, e := ReadMeta(home)
		if e == nil && current.Token != meta.Token {
			return nil
		}
		if os.IsNotExist(e) {
			if e := lockWriter(f); e == nil {
				return nil
			} else if !errors.Is(e, unix.EWOULDBLOCK) {
				return e
			}
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
