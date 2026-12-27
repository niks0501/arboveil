package redact

import (
	"net/url"
	"strings"
	"testing"
)

// Verifies secrets containing JSON-escaped characters (<, >, &, ", \) are scrubbed before JSON marshaling.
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

// Captured request URLs must redact query values, bare query segments,
// credentials, and registered or live-pattern secrets (including percent-encoded forms)
// without mutating the caller's url.URL.
func TestScrubRequestURIRedactsQueryAndEncodedSecrets(t *testing.T) {
	m := NewMasker()
	m.Add("known-secret-42")
	m.Add("sec/ret&val")
	m.Add("span&across")
	m.Add("space key secret")

	cases := []struct {
		name      string
		url       *url.URL
		want      string
		forbidden []string
	}{
		{
			name: "plain path",
			url:  &url.URL{Path: "/health"},
			want: "/health",
		},
		{
			name: "plain percent-encoded path without secrets",
			url:  &url.URL{Path: "/files/hello world.txt", RawPath: "/files/hello%20world.txt"},
			want: "/files/hello%20world.txt",
		},
		{
			name:      "query values and empty value",
			url:       &url.URL{Path: "/callback", RawQuery: "token=opaque_reset_999&page=2&debug="},
			want:      "/callback?token=[REDACTED]&page=[REDACTED]&debug=",
			forbidden: []string{"opaque_reset_999", "page=2"},
		},
		{
			name:      "bare query token and semicolon separator",
			url:       &url.URL{Path: "/verify", RawQuery: "opaque_magic_link;sig=hmac_xyz"},
			want:      "/verify?[REDACTED];sig=[REDACTED]",
			forbidden: []string{"opaque_magic_link", "hmac_xyz"},
		},
		{
			name:      "registered secret and live key in path",
			url:       &url.URL{Path: "/users/known-secret-42/keys/sk_live_path_987654"},
			want:      "/users/[REDACTED]/keys/[REDACTED]",
			forbidden: []string{"known-secret-42", "sk_live_path_987654"},
		},
		{
			name:      "percent-encoded secret in raw path",
			url:       &url.URL{Path: "/items/sec/ret&val/view", RawPath: "/items/sec%2Fret%26val/view"},
			want:      "/items/[REDACTED]/view",
			forbidden: []string{"sec%2Fret%26val", "sec/ret&val"},
		},
		{
			name:      "percent-encoded live key in path",
			url:       &url.URL{Path: "/items/sk_live_123456", RawPath: "/items/%73%6b%5f%6c%69%76%65%5f%31%32%33%34%35%36"},
			want:      "/items/[REDACTED]",
			forbidden: []string{"sk_live_123456", "%73%6b"},
		},
		{
			name:      "registered secret in query key and spanning separator",
			url:       &url.URL{Path: "/q", RawQuery: "space+key+secret=1&a=span&across=2"},
			want:      "/q?[REDACTED]=[REDACTED]&a=[REDACTED]",
			forbidden: []string{"space+key+secret", "space key secret", "span", "across"},
		},
		{
			name:      "opaque URL with userinfo and query",
			url:       &url.URL{Scheme: "http", Opaque: "//alice:hunter2@example.com/v1/items", RawQuery: "token=abc123"},
			want:      "http://[REDACTED]@example.com/v1/items?token=[REDACTED]",
			forbidden: []string{"alice", "hunter2", "abc123"},
		},
		{
			name: "force empty query marker",
			url:  &url.URL{Path: "/ping", ForceQuery: true},
			want: "/ping?",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.url.RequestURI()
			got := m.ScrubRequestURI(tc.url)
			if got != tc.want {
				t.Fatalf("ScrubRequestURI(%q) = %q, want %q", before, got, tc.want)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Fatalf("ScrubRequestURI(%q) leaked %q in %q", before, bad, got)
				}
			}
			if after := tc.url.RequestURI(); after != before {
				t.Fatalf("ScrubRequestURI mutated url.URL: before=%q after=%q", before, after)
			}
			if again := m.ScrubRequestURIString(got); again != got {
				t.Fatalf("ScrubRequestURIString not idempotent: first=%q second=%q", got, again)
			}
		})
	}

	// Malformed percent sequences must not prevent decoding and scrubbing later segments.
	if gotMalformed := m.ScrubRequestURIString("/items/%ZZ/sec%2Fret%26val/view?token=raw"); gotMalformed != "/items/%ZZ/[REDACTED]/view?token=[REDACTED]" {
		t.Fatalf("ScrubRequestURIString malformed percent = %q", gotMalformed)
	}

	// Nil masker must still redact query values and live keys safely.
	var nilMasker *Masker
	gotNil := nilMasker.ScrubRequestURI(&url.URL{Path: "/p/sk_live_abcdef123", RawQuery: "token=secret_val"})
	if gotNil != "/p/[REDACTED]?token=[REDACTED]" {
		t.Fatalf("nil masker ScrubRequestURI = %q", gotNil)
	}

	// Secrets registered after initial scrubbing must still be caught on re-scrub.
	latePath := m.ScrubRequestURI(&url.URL{Path: "/files/late added secret/item", RawPath: "/files/late%20added%20secret/item"})
	m.Add("late added secret")
	if rescrubbed := m.ScrubRequestURIString(latePath); rescrubbed != "/files/[REDACTED]/item" {
		t.Fatalf("late secret was not scrubbed on reread: %q", rescrubbed)
	}
}

// Task intent: redacting output that repeats a short secret keeps to the small
// memory budget and still covers every byte.
func TestScrubCutOfARepeatingSecretStaysSmall(t *testing.T) {
	m := NewMasker()
	m.Add("aaaa")
	text := strings.Repeat("a", 32<<10)
	var out string
	allocations := testing.AllocsPerRun(1, func() { out, _ = m.ScrubCut(text, 0) })
	if out != "[REDACTED]" {
		t.Fatalf("got %d bytes", len(out))
	}
	if allocations > 100 {
		t.Fatalf("%v allocations", allocations)
	}
}

// Intent: regression - a registered secret ending with '=' whose prefix is
// percent- or plus-encoded in a query key must never leak across the '='
// delimiter in ScrubRequestURI or ScrubRequestURIString.
func TestScrubRequestURIRedactsEncodedSecretSpanningEquals(t *testing.T) {
	m := NewMasker()
	m.Add("sec_  & &=")
	m.Add("my secret=")

	cases := []struct {
		name      string
		rawQuery  string
		forbidden []string
	}{
		{
			name:      "percent-encoded ampersands before equals",
			rawQuery:  "sec_  %26 %26==1&ok=2",
			forbidden: []string{"sec_  & &=", "sec_  %26 %26="},
		},
		{
			name:      "plus-encoded space before equals",
			rawQuery:  "my+secret==1&ok=2",
			forbidden: []string{"my secret=", "my+secret="},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &url.URL{Path: "/api/items", RawQuery: tc.rawQuery}
			got := m.ScrubRequestURI(u)
			decoded := unescapePercent(got, true)
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) || strings.Contains(decoded, bad) {
					t.Fatalf("ScrubRequestURI leaked %q in %q (decoded %q)", bad, got, decoded)
				}
			}
			if again := m.ScrubRequestURIString(got); again != got {
				t.Fatalf("ScrubRequestURIString not idempotent: %q vs %q", got, again)
			}
		})
	}
}
