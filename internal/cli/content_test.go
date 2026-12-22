package cli_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Warm reuse must follow the exact npm lock bytes, including across daemon replacement.
func TestWarmLockContents(t *testing.T) {
	s := prepareStack(t)
	lock, err := os.ReadFile("../../site/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.wt, "package-lock.json")
	manifest := filepath.Join(s.wt, ".arboveil", "deps-manifest.json")
	env := filepath.Join(s.wt, ".env")
	read := func(p string) []byte {
		t.Helper()
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	stamp := func(p string) time.Time {
		t.Helper()
		st, e := os.Stat(p)
		if e != nil {
			t.Fatal(e)
		}
		return st.ModTime()
	}
	touch := func(p string, when time.Time) {
		t.Helper()
		if e := os.Chtimes(p, when, when); e != nil {
			t.Fatal(e)
		}
	}
	writeLocks := func(b []byte) {
		for _, root := range []string{s.root, s.wt} {
			mustWriteFile(t, filepath.Join(root, "package-lock.json"), string(b))
		}
	}
	writeLocks(lock)
	s.run(t, "hydrate")
	saved := read(manifest)
	if !bytes.Contains(saved, []byte(fmt.Sprintf("%x", sha256.Sum256(lock)))) || !bytes.Contains(saved, []byte(`"tier": "hash-pool"`)) {
		t.Fatal("npm lock did not select the matching pool")
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	touch(manifest, old)
	s.server.Shutdown()
	s.start(t)
	s.run(t, "hydrate")
	if !stamp(manifest).Equal(old) || !bytes.Equal(saved, read(manifest)) {
		t.Fatal("replacement rewrote compatible manifest")
	}
	for _, bad := range []string{"", "invalid"} {
		broken := bytes.Replace(saved, []byte(fmt.Sprintf("%x", sha256.Sum256(lock))), []byte(bad), 1)
		mustWriteFile(t, manifest, string(broken))
		s.run(t, "hydrate")
		if !bytes.Equal(saved, read(manifest)) {
			t.Fatal("unverified lock hash survived hydration")
		}
	}
	var samples []time.Duration
	for range 15 {
		start := time.Now()
		s.run(t, "hydrate")
		samples = append(samples, time.Since(start))
	}
	slices.Sort(samples)
	t.Logf("%d-byte npm lock in both checkouts: median hydrate %v", len(lock), samples[len(samples)/2])
	touch(env, old)
	touch(path, old)
	s.run(t, "hydrate")
	if !stamp(env).Equal(old) {
		t.Error("timestamp-only touch rewrote generated env")
	}
	changed := bytes.Replace(lock, []byte(`"name": "arboveil-docs"`), []byte(`"name": "arboveil-test"`), 1)
	if bytes.Equal(lock, changed) {
		t.Fatal("missing package name")
	}
	main := filepath.Join(s.root, "package-lock.json")
	mainTime := stamp(main)
	writeLocks(changed)
	touch(path, old)
	touch(main, mainTime)
	s.run(t, "hydrate")
	if !bytes.Contains(read(manifest), []byte(fmt.Sprintf("%x", sha256.Sum256(changed)))) {
		t.Fatal("equal-size edit with restored times reused stale dependencies")
	}
}
