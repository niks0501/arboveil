package db

import (
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/envfile"
	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

func genDBNameInput(t *rapid.T, label string) string {
	// Mix short ASCII, long ASCII (>35 chars so combined exceeds 63), and arbitrary
	// Unicode so both non-ASCII collapsing and hash-truncation run every check.
	switch rapid.IntRange(0, 2).Draw(t, label+"_kind") {
	case 0:
		return rapid.StringMatching(`[A-Za-z0-9._/-]{0,20}`).Draw(t, label)
	case 1:
		return rapid.StringMatching(`[A-Za-z0-9._/-]{35,90}`).Draw(t, label)
	default:
		return rapid.StringN(0, 120, 120).Draw(t, label)
	}
}

// Intent: SanitizeDBName always yields a valid <=63-char SQL identifier
// containing _av_ for arbitrary Unicode and long ASCII inputs, and ShadowName on
// that identifier is distinct, <=63 chars, valid, and retains _av_.
func TestPropSanitizeDBNameAndShadowNameInvariants(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		base := genDBNameInput(t, "base")
		slug := genDBNameInput(t, "slug")

		name := SanitizeDBName(base, slug)
		if len(name) == 0 || len(name) > 63 {
			t.Fatalf("SanitizeDBName(%q, %q) = %q (len %d > 63)", base, slug, name, len(name))
		}
		if err := assertValidIdent(name); err != nil {
			t.Fatalf("SanitizeDBName(%q, %q) = %q failed SQL ident check: %v", base, slug, name, err)
		}
		if !strings.Contains(name, "_av_") {
			t.Fatalf("SanitizeDBName(%q, %q) = %q missing _av_ marker", base, slug, name)
		}
		if again := SanitizeDBName(base, slug); again != name {
			t.Fatalf("SanitizeDBName not deterministic: %q vs %q", name, again)
		}

		shadow := envfile.ShadowName(name)
		if shadow == name {
			t.Fatalf("ShadowName(%q) collided with db name", name)
		}
		if len(shadow) == 0 || len(shadow) > 63 {
			t.Fatalf("ShadowName(%q) = %q (len %d > 63)", name, shadow, len(shadow))
		}
		if err := assertValidIdent(shadow); err != nil {
			t.Fatalf("ShadowName(%q) = %q failed SQL ident check: %v", name, shadow, err)
		}
		if !strings.Contains(shadow, "_av_") {
			t.Fatalf("ShadowName(%q) = %q missing _av_ marker", name, shadow)
		}
	})
}
