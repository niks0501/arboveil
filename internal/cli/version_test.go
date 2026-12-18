package cli

import "testing"

// Intent: release builds stamp Version with -ldflags, and --version must report that stamp.
func TestVersionStringPrefersStampedVersion(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })

	Version = "1.2.3"
	if got := versionString(); got != "1.2.3" {
		t.Fatalf("versionString() = %q, want stamped %q", got, "1.2.3")
	}
}

// Intent: an unstamped checkout build reports the dev marker instead of a stale release number.
func TestVersionStringDevMarkerWithoutStamp(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })

	Version = "dev"
	if got := versionString(); got != "dev" {
		t.Fatalf("versionString() = %q, want %q for an unstamped test binary", got, "dev")
	}
}

// Intent: `go install ...@vX.Y.Z` reports the tag, while checkout builds never pass as a release.
func TestTaggedModuleVersion(t *testing.T) {
	cases := []struct {
		recorded string
		want     string
		tagged   bool
	}{
		{"v0.1.0", "0.1.0", true},
		{"v0.1.0-rc1", "0.1.0-rc1", true},
		{"v0.0.0-20261218154843-55e2ad6bf724+dirty", "", false},
		{"v0.1.1-0.20261218154843-55e2ad6bf724", "", false},
		{"(devel)", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, tagged := taggedModuleVersion(tc.recorded)
		if got != tc.want || tagged != tc.tagged {
			t.Errorf("taggedModuleVersion(%q) = (%q, %v), want (%q, %v)", tc.recorded, got, tagged, tc.want, tc.tagged)
		}
	}
}
