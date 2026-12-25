package onboarding

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/fileinput"
)

// A Root confines operations even if an ancestor changes after preflight.
// Lstat also rejects links whose targets would be inside the root.
func openScope(dir string) (*os.Root, error) {
	if !filepath.IsAbs(dir) || strings.Contains("/"+filepath.ToSlash(dir)+"/", "/../") {
		return nil, fmt.Errorf("expected a clean absolute directory: %s", dir)
	}
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("unsafe directory: %s", dir)
	}
	return os.OpenRoot(dir)
}

type change struct {
	name          string
	before, after []byte
	mode          os.FileMode
}

func readChange(root *os.Root, name string) (change, error) {
	c := change{name: name, mode: 0644}
	if !filepath.IsLocal(name) {
		return c, fmt.Errorf("outside scope: %s", name)
	}
	path := ""
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if os.IsNotExist(err) {
			return c, nil
		}
		if err != nil {
			return c, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (path != filepath.Clean(name) && !info.IsDir()) {
			return c, fmt.Errorf("unsafe path: %s", path)
		}
		if path == filepath.Clean(name) {
			if !info.Mode().IsRegular() {
				return c, fmt.Errorf("not a regular file: %s", name)
			}
			c.mode = info.Mode().Perm()
			f, err := root.Open(name)
			if err != nil {
				return c, err
			}
			defer f.Close()
			if !fileinput.SingleLink(f) {
				return c, fmt.Errorf("unsafe link: %s", name)
			}
			c.before, err = io.ReadAll(f)
			return c, err
		}
	}
	return c, fmt.Errorf("invalid destination %s", name)
}

func (c change) apply(root *os.Root) error {
	if bytes.Equal(c.before, c.after) && (c.before == nil) == (c.after == nil) {
		return nil
	}
	now, err := readChange(root, c.name)
	if err != nil {
		return err
	}
	if (now.before == nil) != (c.before == nil) || !bytes.Equal(now.before, c.before) {
		return fmt.Errorf("destination changed: %s", c.name)
	}
	if c.after == nil {
		return root.Remove(c.name)
	}
	if err := root.MkdirAll(filepath.Dir(c.name), 0755); err != nil {
		return err
	}
	// Never truncate a user file or write through a hard link.
	name := c.name
	if c.before != nil {
		name += "." + rand.Text()
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, c.mode)
	if err != nil {
		return err
	}
	_, err = f.Write(c.after)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && name != c.name {
		err = root.Rename(name, c.name)
	}
	if err != nil {
		root.Remove(name)
	}
	return err
}
