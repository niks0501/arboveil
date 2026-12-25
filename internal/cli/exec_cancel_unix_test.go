//go:build !windows

package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// Task intent: a signal that arrives while exec waits for the daemon stops the
// command from starting.
func TestRunTreeStartsNothingAfterASignal(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	abandoned := make(chan struct{})
	// A daemon that answers only once it is given up, or too late.
	guard := func(supervisor.Owned) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			return err
		}
		select {
		case <-abandoned:
			return errors.New("abandoned")
		case <-time.After(5 * time.Second):
			return nil
		}
	}
	res, err := runTree(exec.Command("touch", ran), 0, guard, func() { close(abandoned) })
	if err != nil || !res.unstarted || res.code != 128+int(syscall.SIGTERM) {
		t.Fatalf("got %+v, %v", res, err)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("the command ran: %v", err)
	}
}
