//go:build windows

package daemon

import (
	"context"
	"os"

	"golang.org/x/sys/windows"
)

func lockWriter(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}

// Only process exit unmaps the Windows executable. Pin the process before sending the request so PID reuse cannot redirect the wait.
func waitShutdown(ctx context.Context, meta Meta, home string, send func() error) error {
	if meta.PID == os.Getpid() {
		return send()
	}
	h, e := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(meta.PID))
	if e != nil {
		return e
	}
	defer windows.CloseHandle(h)
	if e = send(); e != nil {
		return e
	}
	for ctx.Err() == nil {
		state, e := windows.WaitForSingleObject(h, 100)
		if e != nil {
			return e
		}
		if state == windows.WAIT_OBJECT_0 {
			return nil
		}
	}
	return ctx.Err()
}
