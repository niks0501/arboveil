package redact

import (
	"strings"
	"testing"
)

// Source: ARBO-4 F12 (secrets containing JSON-escaped characters <, >, &, ", \ must be scrubbed before JSON marshaling).
func TestMarshalIndentedJSONScrubsEscapedSecretCharacters(t *testing.T) {
	secret := `p@ss<"word">&\secret123`
	m := NewMasker()
	m.Add(secret)

	out, err := m.MarshalIndentedJSON(map[string]any{
		"ok":     false,
		"reason": "connection failed with " + secret,
		"nested": []any{map[string]any{"val": secret}},
	})
	if err != nil {
		t.Fatalf("MarshalIndentedJSON failed: %v", err)
	}
	s := string(out)
	for _, needle := range []string{secret, "word", "secret123", `\u003c`, `\"word\"`} {
		if strings.Contains(s, needle) {
			t.Fatalf("secret fragment %q leaked in JSON output:\n%s", needle, s)
		}
	}
	if !strings.Contains(s, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] marker in JSON output:\n%s", s)
	}
}
