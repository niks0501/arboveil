package fileinput

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

type touchOnRead struct{ path string }

func (w touchOnRead) Write(b []byte) (int, error) {
	modified := time.Now().Add(-time.Hour)
	return len(b), os.Chtimes(w.path, modified, modified)
}

// A file changing during streaming cannot certify a complete hydration snapshot.
func TestUnstableRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "package-lock.json")
	if err := os.WriteFile(path, []byte(`{"name":"preview","lockfileVersion":3}`), 0600); err != nil {
		t.Fatal(err)
	}
	var inputs Snapshot
	if _, err := inputs.observe(path, touchOnRead{path}); err == nil || inputs.Matches() {
		t.Fatal("accepted an unstable read")
	}
}
