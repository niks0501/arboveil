package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Intent (the v0.3 plan's active preview limit): unlimited by default, set in
// the machine config, and ARBOVEIL_MAX_ACTIVE_PREVIEWS overrides it.
func TestMaxActivePreviews(t *testing.T) {
	home := t.TempDir()
	want := func(n int) {
		t.Helper()
		if got, err := MaxActivePreviews(home); err != nil || got != n {
			t.Fatalf("limit = %d, %v; want %d", got, err, n)
		}
	}
	want(0)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("max_active_previews = 3\n[proxy]\nport = 1400\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want(3)
	t.Setenv("ARBOVEIL_MAX_ACTIVE_PREVIEWS", "5")
	want(5)
	t.Setenv("ARBOVEIL_MAX_ACTIVE_PREVIEWS", "0")
	want(0)
	for _, bad := range []string{"-1", "many"} {
		t.Setenv("ARBOVEIL_MAX_ACTIVE_PREVIEWS", bad)
		if _, err := MaxActivePreviews(home); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
