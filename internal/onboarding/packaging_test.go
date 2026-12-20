package onboarding

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	semverRe          = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
	sha256HexRe       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	manifestHolderRe  = regexp.MustCompile(`\bVERSION\b|SHA256_[A-Z0-9_]*`)
	brewVersionRe     = regexp.MustCompile(`(?m)^\s*version\s+"([^"]+)"\s*$`)
	brewSHA256Re      = regexp.MustCompile(`(?m)^\s*sha256\s+"([^"]+)"\s*$`)
	brewHookRe        = regexp.MustCompile(`(?m)^\s*def\s+(?:pre|post)_install\b`)
	npmBuildHookRe    = regexp.MustCompile(`(?i)\b(?:preinstall|postinstall)\b|["']?scripts["']?\s*[:=]|\.scripts\b`)
	skillInstallRefRe = regexp.MustCompile(`(?i)\bSKILL\.md\b|\barboveil\s+skill\b|\bskill\s+install\b|["']skill["']|\.agents/skills|\.claude/skills|\.gemini/config/skills`)
)

func repoFile(t *testing.T, elems ...string) []byte {
	t.Helper()
	parts := append([]string{"..", ".."}, elems...)
	path := filepath.Join(parts...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", strings.Join(elems, "/"), err)
	}
	return raw
}

// Enforces docs/packaging/README.md: committed Scoop and Homebrew manifests never ship template placeholders.
func TestCommittedPackagingManifestsHaveNoPlaceholders(t *testing.T) {
	t.Run("scoop", func(t *testing.T) {
		raw := repoFile(t, "docs", "packaging", "scoop", "arboveil.json")
		if match := manifestHolderRe.FindString(string(raw)); match != "" {
			t.Fatalf("docs/packaging/scoop/arboveil.json contains template placeholder %q", match)
		}
		var manifest struct {
			Version      string `json:"version"`
			Architecture map[string]struct {
				URL  string `json:"url"`
				Hash string `json:"hash"`
			} `json:"architecture"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatalf("docs/packaging/scoop/arboveil.json invalid JSON: %v", err)
		}
		if !semverRe.MatchString(manifest.Version) {
			t.Fatalf("docs/packaging/scoop/arboveil.json version %q is not a semver release", manifest.Version)
		}
		for scoopArch, goArch := range map[string]string{"64bit": "amd64", "arm64": "arm64"} {
			entry, ok := manifest.Architecture[scoopArch]
			if !ok {
				t.Fatalf("docs/packaging/scoop/arboveil.json missing architecture %q", scoopArch)
			}
			if !sha256HexRe.MatchString(entry.Hash) {
				t.Fatalf("docs/packaging/scoop/arboveil.json architecture %q hash %q is not a 64-char hex SHA-256 digest", scoopArch, entry.Hash)
			}
			wantSuffix := fmt.Sprintf("/v%s/arboveil_%s_windows_%s.zip", manifest.Version, manifest.Version, goArch)
			if !strings.HasSuffix(entry.URL, wantSuffix) {
				t.Fatalf("docs/packaging/scoop/arboveil.json architecture %q url %q does not end with %q", scoopArch, entry.URL, wantSuffix)
			}
		}
	})

	t.Run("homebrew", func(t *testing.T) {
		raw := repoFile(t, "docs", "packaging", "homebrew", "arboveil.rb")
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if match := manifestHolderRe.FindString(text); match != "" {
			t.Fatalf("docs/packaging/homebrew/arboveil.rb contains template placeholder %q", match)
		}
		versions := brewVersionRe.FindAllStringSubmatch(text, -1)
		if len(versions) != 1 || !semverRe.MatchString(versions[0][1]) {
			t.Fatalf("docs/packaging/homebrew/arboveil.rb must declare exactly one semver version, found %v", versions)
		}
		digests := brewSHA256Re.FindAllStringSubmatch(text, -1)
		if len(digests) != 4 {
			t.Fatalf("docs/packaging/homebrew/arboveil.rb must declare 4 sha256 digests, found %d", len(digests))
		}
		for _, m := range digests {
			if !sha256HexRe.MatchString(m[1]) {
				t.Fatalf("docs/packaging/homebrew/arboveil.rb sha256 %q is not a 64-char hex digest", m[1])
			}
		}
		for _, archive := range []string{"darwin_arm64.tar.gz", "darwin_amd64.tar.gz", "linux_arm64.tar.gz", "linux_amd64.tar.gz"} {
			if !strings.Contains(text, archive) {
				t.Fatalf("docs/packaging/homebrew/arboveil.rb missing archive target %q", archive)
			}
		}
	})
}

// Enforces docs/packaging/README.md: packaging manifests and npm scripts never auto-install SKILL.md.
func TestPackagingHasNoSkillInstallScripts(t *testing.T) {
	for _, rel := range [][]string{
		{"docs", "packaging", "scoop", "arboveil.json"},
		{"docs", "packaging", "scoop", "arboveil.json.template"},
	} {
		path := strings.Join(rel, "/")
		raw := repoFile(t, rel...)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s invalid JSON: %v", path, err)
		}
		for _, hook := range []string{"pre_install", "installer", "post_install"} {
			if _, exists := doc[hook]; exists {
				t.Fatalf("%s must not define %q install hook; skill setup is opt-in via arboveil skill install --global", path, hook)
			}
		}
		if match := skillInstallRefRe.FindString(string(raw)); match != "" {
			t.Fatalf("%s must not reference skill installation (%q)", path, match)
		}
	}

	for _, rel := range [][]string{
		{"docs", "packaging", "homebrew", "arboveil.rb"},
		{"docs", "packaging", "homebrew", "arboveil.rb.template"},
	} {
		path := strings.Join(rel, "/")
		text := strings.ReplaceAll(string(repoFile(t, rel...)), "\r\n", "\n")
		if match := brewHookRe.FindString(text); match != "" {
			t.Fatalf("%s must not define %q; skill setup is opt-in via arboveil skill install --global", path, strings.TrimSpace(match))
		}
		if match := skillInstallRefRe.FindString(text); match != "" {
			t.Fatalf("%s must not reference skill installation (%q)", path, match)
		}
	}

	pkgRaw := repoFile(t, "npm", "arboveil", "package.json")
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(pkgRaw, &pkg); err != nil {
		t.Fatalf("npm/arboveil/package.json invalid JSON: %v", err)
	}
	for _, hook := range []string{"preinstall", "install", "postinstall", "prepare"} {
		if script, exists := pkg.Scripts[hook]; exists {
			t.Fatalf("npm/arboveil/package.json must not define lifecycle script %q (%q); skill setup is opt-in", hook, script)
		}
	}
	if match := skillInstallRefRe.FindString(string(pkgRaw)); match != "" {
		t.Fatalf("npm/arboveil/package.json must not reference skill installation (%q)", match)
	}

	buildText := string(repoFile(t, "npm", "scripts", "build-packages.mjs"))
	if match := npmBuildHookRe.FindString(buildText); match != "" {
		t.Fatalf("npm/scripts/build-packages.mjs must not emit npm install scripts (%q); skill setup is opt-in", match)
	}
	if match := skillInstallRefRe.FindString(buildText); match != "" {
		t.Fatalf("npm/scripts/build-packages.mjs must not reference skill installation (%q)", match)
	}

	launcherText := string(repoFile(t, "npm", "arboveil", "bin", "arboveil.js"))
	if match := skillInstallRefRe.FindString(launcherText); match != "" {
		t.Fatalf("npm/arboveil/bin/arboveil.js must not reference skill installation (%q)", match)
	}
}
