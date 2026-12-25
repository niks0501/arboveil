//go:build !windows

package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// Intent: the daemon stops a command's tree when its exec drops away, and only
// then: not on release, and not because the daemon itself is shutting down.
func TestHoldStopsATreeOnlyWhenItsExecDrops(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave func(*Daemon, *ExecHold)
		stops bool
	}{
		{"released", func(_ *Daemon, h *ExecHold) { h.Release() }, false},
		{"daemon stopped", func(d *Daemon, _ *ExecHold) { d.Shutdown() }, false},
		{"dropped", func(_ *Daemon, h *ExecHold) { h.Close() }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			port := ln.Addr().(*net.TCPAddr).Port
			_ = ln.Close()
			home := t.TempDir()
			d, e := Start(Options{HomeDir: home, ProxyPort: port})
			if e != nil {
				t.Fatal(e)
			}
			defer d.Shutdown()

			// Its own mark: the daemon stops every process on the computer that has it.
			var token [12]byte
			if _, e := rand.Read(token[:]); e != nil {
				t.Fatal(e)
			}
			mark := supervisor.MarkPrefix + hex.EncodeToString(token[:]) + "=1"
			worker := exec.Command("sleep", "60")
			worker.Env = append(os.Environ(), mark)
			if e := worker.Start(); e != nil {
				t.Fatal(e)
			}
			ended := make(chan struct{})
			go func() { _ = worker.Wait(); close(ended) }()
			t.Cleanup(func() { _ = worker.Process.Kill(); <-ended })

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			hold, e := HoldExec(ctx, home)
			if e != nil {
				t.Fatal(e)
			}
			defer hold.Close()
			if e := hold.Guard(supervisor.Owned{Mark: mark}); e != nil {
				t.Fatal(e)
			}
			tc.leave(d, hold)

			wait := 4 * time.Second
			if tc.stops {
				wait = 10 * time.Second
			}
			select {
			case <-ended:
				if !tc.stops {
					t.Fatal("the worker was stopped")
				}
			case <-time.After(wait):
				if tc.stops {
					t.Fatal("the worker survived")
				}
			}
		})
	}
}
