//go:build !windows

package daemon

import (
	"context"
	"os"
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
	for {
		current, e := ReadMeta(home)
		if os.IsNotExist(e) || e == nil && current.Token != meta.Token {
			return nil
		}
		if e != nil {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
