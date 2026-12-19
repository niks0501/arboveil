package deps

import (
	"testing"
)

// Intent: ARBO-42 Part 1 item 5 - yarn.lock install fallback and Tier-1 flag drift detection.
func TestYarnFallbackAndFlagDriftDetection(t *testing.T) {
	got := resolveInstallCmd("node_modules", "yarn.lock", nil)
	want := "yarn install --frozen-lockfile --prefer-offline"
	if got != want {
		t.Fatalf("resolveInstallCmd(yarn.lock) = %q, want %q", got, want)
	}

	// Override still takes precedence over default yarn.lock fallback.
	if ov := resolveInstallCmd("node_modules", "yarn.lock", map[string]string{"node_modules": "yarn --immutable"}); ov != "yarn --immutable" {
		t.Fatalf("expected override to win, got %q", ov)
	}

	if !isFlagDriftError("error: unknown flag '--offline'") {
		t.Fatalf("expected unknown flag error to be classified as flag drift")
	}
	if !isFlagDriftError("unrecognized option '--frozen-lockfile'") {
		t.Fatalf("expected unrecognized option to be classified as flag drift")
	}
	if isFlagDriftError("store cache miss: package not found offline") {
		t.Fatalf("expected ordinary cache miss not to be classified as flag drift")
	}
}
