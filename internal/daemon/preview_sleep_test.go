package daemon

import (
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/gitwt"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func newSleepTestPreview(t *testing.T, stop, del func(string) error) *preview {
	t.Helper()
	d, err := Start(Options{HomeDir: t.TempDir(), ProxyPort: freePort(t)})
	if err != nil {
		t.Fatalf("daemon Start failed: %v", err)
	}
	t.Cleanup(d.Shutdown)
	key := filepath.Join(t.TempDir(), "wt-sleep")
	s := &session{}
	p := &preview{
		d: d, session: s, h: &Hydration{Worktree: &gitwt.Info{WorktreePath: key}},
		idle: time.Hour, last: time.Now().Add(-2 * time.Hour),
		stopFn: stop, deleteFn: del,
	}
	s.preview = p
	s.running = [32]byte{1}
	t.Cleanup(func() {
		p.mu.Lock()
		p.retired = true
		if p.timer != nil {
			p.timer.Stop()
		}
		p.mu.Unlock()
	})
	return p
}

// Regression for ARBO-27: a failed teardown must not report sleeping, and
// must keep retrying instead of leaving the preview stuck.
func TestSleepFailuresKeepPreviewRunning(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stopErr     error
		deleteErr   error
		wantRunning bool // session fingerprint retained
	}{
		{"stop fails", errors.New("terminate denied"), nil, true},
		{"delete fails", nil, errors.New("services delete blocked"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stops, dels int
			p := newSleepTestPreview(t,
				func(string) error { stops++; return tc.stopErr },
				func(string) error { dels++; return tc.deleteErr })

			p.sleep()

			if got := p.State(); got != "running" {
				t.Fatalf("state after failed teardown = %q, want running", got)
			}
			if (p.session.running != [32]byte{}) != tc.wantRunning {
				t.Fatalf("session fingerprint retained = %v, want %v", p.session.running != [32]byte{}, tc.wantRunning)
			}
			if p.timer == nil {
				t.Fatal("expected idle timer re-armed for retry")
			}
			if tc.stopErr != nil && dels != 0 {
				t.Fatalf("service records deleted despite failed stop")
			}

			// Acquire must not start a wake over live state.
			release, err := p.Acquire(t.Context())
			if err != nil {
				t.Fatalf("Acquire: %v", err)
			}
			release()
			if p.flight != nil {
				t.Fatal("wake started after failed teardown")
			}

			// Retry succeeds once the fault clears.
			tc.stopErr, tc.deleteErr = nil, nil
			p.mu.Lock()
			p.last = time.Now().Add(-2 * time.Hour)
			p.mu.Unlock()
			p.sleep()
			if got := p.State(); got != "sleeping" {
				t.Fatalf("state after successful retry = %q, want sleeping", got)
			}
		})
	}
}
