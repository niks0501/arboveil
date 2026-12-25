//go:build windows

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const consoleReportEnv = "ARBOVEIL_TEST_CONSOLE_REPORT"

// The test binary stands in for the daemon executable. It answers before
// testing parses the daemon's arguments.
func TestMain(m *testing.M) {
	if report := os.Getenv(consoleReportEnv); report != "" {
		cp, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleCP").Call()
		tmp := report + ".tmp"
		if os.WriteFile(tmp, []byte(strconv.FormatUint(uint64(cp), 10)), 0o600) != nil || os.Rename(tmp, report) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Intent: git run by the background daemon must not end with 0xc000013a, which
// happens to children of a daemon that has no console to hand down.
func TestDetachedDaemonHasAConsoleForItsChildren(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: the child holds it as its working directory until it exits.
	home, err := os.MkdirTemp("", "arboveil-console-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(home) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	report := filepath.Join(home, "console")
	t.Setenv(consoleReportEnv, report)
	if err := startDetachedDaemon(exe, home, 0); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		got, err := os.ReadFile(report)
		if err == nil {
			if string(got) == "0" {
				t.Fatal("the daemon started without a console")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon never reported: %v", err)
		}
	}
}
