// Package fileinput tracks exact hydration inputs in memory. Never serialize a
// snapshot: it can include fingerprints of private environment files.
package fileinput

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// An empty digest means absent, not a zero-byte file. Metadata only guards
// against changes during a read; it never establishes a cache hit.
func digest(path string, dst io.Writer) (string, error) {
	before, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err == nil && before.Mode()&os.ModeSymlink != 0 {
		before, err = os.Stat(path)
	}
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file at %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	stable := func(info os.FileInfo, err error) bool {
		return err == nil && info.Mode().IsRegular() && os.SameFile(before, info) && before.Size() == info.Size() && before.ModTime().Equal(info.ModTime())
	}
	changed := func() error { return fmt.Errorf("%s changed while reading; retry hydration", path) }
	if !stable(f.Stat()) {
		return "", changed()
	}
	h := sha256.New()
	var w io.Writer = h
	if dst != nil {
		w = io.MultiWriter(h, dst)
	}
	n, err := io.Copy(w, f)
	if err != nil {
		return "", err
	}
	if n != before.Size() || !stable(f.Stat()) || !stable(os.Stat(path)) {
		return "", changed()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type Snapshot struct {
	files   map[string]string
	invalid bool
}

func (s *Snapshot) observe(path string, dst io.Writer) (string, error) {
	sum, err := digest(path, dst)
	if s.files == nil {
		s.files = make(map[string]string)
	}
	if err != nil {
		s.invalid = true
		return "", err
	}
	if old, ok := s.files[path]; ok && old != sum {
		s.invalid = true
		if dst != nil {
			return "", fmt.Errorf("%s changed during setup; retry hydration", path)
		}
	}
	s.files[path] = sum
	return sum, nil
}

// A watch that isn't selected by provisioning can prevent caching, but must
// not turn an unused candidate into a required input.
func (s *Snapshot) Watch(path string) {
	path = filepath.Clean(path)
	if _, ok := s.files[path]; !ok {
		_, _ = s.observe(path, nil)
	}
}

func (s *Snapshot) Has(path string) bool { _, ok := s.files[filepath.Clean(path)]; return ok }

// Only is the part of the snapshot covering paths, with the digests as observed.
// A path never observed makes it match nothing.
func (s *Snapshot) Only(paths []string) *Snapshot {
	out := &Snapshot{files: map[string]string{}, invalid: s.invalid}
	for _, p := range paths {
		p = filepath.Clean(p)
		sum, ok := s.files[p]
		if !ok {
			out.invalid = true
		}
		out.files[p] = sum
	}
	return out
}

func (s *Snapshot) Matches() bool {
	if s.invalid || s.files == nil {
		return false
	}
	for path, old := range s.files {
		if cur, err := digest(path, nil); err != nil || cur != old {
			return false
		}
	}
	return true
}

func (s *Snapshot) Hash(path string) (string, error) { return s.observe(filepath.Clean(path), nil) }

// ReadFile binds the digest to the bytes actually parsed, not a later reread.
func (s *Snapshot) ReadFile(path string) ([]byte, error) {
	buf := bytes.NewBuffer([]byte{})
	sum, err := s.observe(filepath.Clean(path), buf)
	if err != nil {
		return nil, err
	}
	if sum == "" {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// Write verifies the previous input before replacing it, then expects exactly
// the bytes generated here, even if a hook edits them before the final check.
func (s *Snapshot) Write(path string, b []byte, mode os.FileMode, skipIdentical bool) error {
	path = filepath.Clean(path)
	prev, err := digest(path, nil)
	if err != nil {
		return err
	}
	if old, ok := s.files[path]; ok && old != prev {
		return fmt.Errorf("%s changed before writing; retry hydration", path)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(b))
	if !skipIdentical || prev != sum {
		if err := os.WriteFile(path, b, mode); err != nil {
			return err
		}
	}
	if s.files == nil {
		s.files = make(map[string]string)
	}
	s.files[path] = sum
	return nil
}
