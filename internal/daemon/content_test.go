package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type contentFixture struct {
	t                  *testing.T
	home, main, linked string
	daemon             *Daemon
	req                hydrateRequest
}

func newContentFixture(t *testing.T) *contentFixture {
	f := &contentFixture{t: t, home: t.TempDir(), main: t.TempDir(), linked: t.TempDir()}
	d, err := Start(Options{HomeDir: f.home, ProxyPort: freeLoopbackPort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	f.daemon = d
	f.req = hydrateRequest{
		Worktree: &gitwt.Info{WorktreePath: f.linked, MainRepoPath: f.main, GitCommonDir: filepath.Join(f.main, ".git"), Branch: "feature", Slug: "feature"},
		Config: &config.Config{
			Version: 2, Project: "preview",
			Env:      config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "copy-safe", Rewrite: map[string]string{"APP_URL": "${ORIGIN}"}},
			Database: config.DatabaseConfig{Mode: "none"},
			Deps:     config.DepsConfig{Strategy: "hash-pool", Paths: []string{"web/node_modules"}, Lockfiles: []string{"web/package-lock.json", "custom.lock"}},
		},
	}
	for _, root := range []string{f.main, f.linked} {
		f.write(filepath.Join(root, "web", "package-lock.json"), `{"name":"preview","lockfileVersion":3}`)
	}
	f.write(filepath.Join(f.main, ".env"), "APP_NAME=apricot\n")
	return f
}

func (f *contentFixture) write(path, data string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *contentFixture) read(path string) string {
	f.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *contentFixture) hydrate(want int) string {
	f.t.Helper()
	b, err := json.Marshal(f.req)
	if err != nil {
		f.t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	f.daemon.handleHydrate(rec, httptest.NewRequest("POST", "/hydrate", bytes.NewReader(b)))
	if rec.Code != want {
		f.t.Fatalf("hydrate: got %d, want %d", rec.Code, want)
	}
	return rec.Body.String()
}

func (f *contentFixture) session() *session { return f.daemon.session(f.linked) }

func (f *contentFixture) edit(path, data string) {
	f.t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		f.t.Fatal(err)
	}
	if st.Size() != int64(len(data)) {
		f.t.Fatal("edit must preserve length")
	}
	f.write(path, data)
	if err = os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		f.t.Fatal(err)
	}
}

// Warm setup must compare each configured source, output and neighbor with its own bytes.
func TestWarmInputContents(t *testing.T) {
	f := newContentFixture(t)
	manifest := filepath.Join(f.linked, ".arboveil", "deps-manifest.json")
	var paths []string
	for _, root := range []string{f.main, f.linked} {
		for _, rel := range []string{".env", ".env.example", ".env.template", "custom.lock", "web/package-lock.json", "web/pnpm-lock.yaml", "web/bun.lock", "web/bun.lockb", "web/yarn.lock", "web/composer.lock", "web/uv.lock"} {
			p := filepath.Join(root, rel)
			paths = append(paths, p)
			if rel == "web/bun.lockb" {
				f.write(p, "#!/usr/bin/env bun\n\x00\xff")
			} else if rel != ".env" && rel != "web/package-lock.json" {
				f.write(p, "MODE=preview\r\n")
			}
		}
	}
	f.hydrate(200)
	s := f.session()
	paths = append(paths, manifest)
	if !s.valid(f.req) {
		t.Fatal("complete setup not reusable")
	}
	for _, path := range paths {
		data := f.read(path)
		now := time.Now().Add(-time.Hour)
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
		if !s.valid(f.req) {
			t.Fatalf("touch invalidated %s", path)
		}
		f.edit(path, data[:len(data)-1]+" ")
		if s.valid(f.req) {
			t.Fatalf("missed edit to %s", path)
		}
		f.edit(path, data)
	}
	optional := filepath.Join(f.main, ".env.template")
	if err := os.Remove(optional); err != nil {
		t.Fatal(err)
	}
	if s.valid(f.req) {
		t.Fatal("missed deletion")
	}
	f.hydrate(200)
	if !s.valid(f.req) {
		t.Fatal("stable absence invalidated cache")
	}
	f.write(optional, "")
	if s.valid(f.req) {
		t.Fatal("empty treated as missing")
	}
	f.hydrate(200)
	f.req.Restart = true
	if s.valid(f.req) {
		t.Fatal("restart reused setup")
	}
	f.req.Restart = false
	f.req.Fresh = true
	if s.valid(f.req) {
		t.Fatal("fresh reused setup")
	}
}

// Environment changes must propagate without publishing private fingerprints or modifying main.
func TestWarmEnvironmentIsolation(t *testing.T) {
	f := newContentFixture(t)
	source := filepath.Join(f.main, ".env")
	copyPath := filepath.Join(f.linked, ".env")
	f.hydrate(200)
	f.edit(source, "APP_NAME=kumquat\n")
	reply := f.hydrate(200)
	generated := f.read(copyPath)
	if !strings.Contains(generated, "APP_NAME=kumquat") || !strings.Contains(generated, "APP_URL=") {
		t.Fatal("stale linked value")
	}
	f.edit(copyPath, strings.Replace(generated, "kumquat", "apricot", 1))
	reply += f.hydrate(200)
	if f.read(copyPath) != generated || f.read(source) != "APP_NAME=kumquat\n" {
		t.Fatal("linked edit was not isolated")
	}
	f.daemon.Shutdown()
	for _, data := range []string{generated, f.read(source)} {
		hash := sha256.Sum256([]byte(data))
		encoded := fmt.Sprintf("%x", hash)
		if strings.Contains(reply, encoded) || strings.Contains(reply, "kumquat") {
			t.Fatal("private environment in response")
		}
		for _, root := range []string{f.home, filepath.Join(f.linked, ".arboveil")} {
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if strings.Contains(p, encoded) {
					t.Fatal("private pool key")
				}
				if d.Type().IsRegular() {
					b, e := os.ReadFile(p)
					if e != nil {
						return e
					}
					if bytes.Contains(b, hash[:]) || bytes.Contains(b, []byte(encoded)) {
						t.Fatal("private fingerprint persisted")
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A required input that cannot be verified must not silently select a fallback or overwrite saved state.
func TestWarmReadRecovery(t *testing.T) {
	f := newContentFixture(t)
	f.hydrate(200)
	env := filepath.Join(f.linked, ".env")
	manifest := filepath.Join(f.linked, ".arboveil", "deps-manifest.json")
	saved, generated := f.read(manifest), f.read(env)
	for _, p := range []string{filepath.Join(f.main, ".env"), filepath.Join(f.linked, "web", "package-lock.json"), manifest} {
		data := f.read(p)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
		f.hydrate(500)
		if f.session().cached != nil || f.read(env) != generated || p != manifest && f.read(manifest) != saved {
			t.Fatal("unsafe reuse or overwrite")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		f.write(p, data)
		f.hydrate(200)
		if !f.session().valid(f.req) {
			t.Fatal("repaired inputs not reusable")
		}
	}
	f.write(manifest, `{"entries":`)
	f.hydrate(500)
	if f.read(manifest) != `{"entries":` {
		t.Fatal("overwrote incomplete manifest")
	}
}

// A successful hook can still leave the generated copy out of sync with the loaded environment.
func TestWarmHookMutation(t *testing.T) {
	f := newContentFixture(t)
	f.req.Config.Hooks.PostHydrate = []string{"echo MODE=hook >> .env"}
	f.hydrate(200)
	if !strings.Contains(f.read(filepath.Join(f.linked, ".env")), "MODE=hook") || f.session().cached != nil {
		t.Fatal("hook mutation must prevent caching")
	}
}

// An installer can change a lock after selection. A later snapshot cannot certify that earlier installation.
func TestWarmInstallerMutation(t *testing.T) {
	f := newContentFixture(t)
	f.req.Config.Deps.Strategy = "install"
	f.req.Config.Deps.InstallCmd = map[string]string{"web/node_modules": "echo {} > web/package-lock.json"}
	f.hydrate(200)
	if f.session().cached != nil {
		t.Fatal("cached dependencies under installer-modified lock")
	}
	f.hydrate(200)
	if !f.session().valid(f.req) {
		t.Fatal("stable second install did not recover")
	}
}

// A lockfile selection must never publish an environment fingerprint, even with overlapping settings.
func TestWarmPrivateLockConflict(t *testing.T) {
	f := newContentFixture(t)
	f.req.Config.Deps.Lockfiles = []string{".env"}
	f.req.Config.Deps.Paths = []string{"vendor"}
	f.write(filepath.Join(f.linked, ".env"), "APP_NAME=linked\n")
	f.hydrate(500)
	if _, err := os.Stat(filepath.Join(f.linked, ".arboveil", "deps-manifest.json")); !os.IsNotExist(err) {
		t.Fatal("environment used as a dependency key")
	}
}
