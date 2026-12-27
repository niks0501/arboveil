package redact

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

func percentEncodeSome(t *rapid.T, s string, query bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if query && c == ' ' && rapid.Bool().Draw(t, "plus_space") {
			b.WriteByte('+')
			continue
		}
		if rapid.Bool().Draw(t, "pct_encode") {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// Intent: ScrubRequestURI and ScrubRequestURIString never leak raw or
// percent-encoded registered secrets, live keys, query values, bare query
// segments, or opaque userinfo; never mutate the caller's url.URL; and
// ScrubRequestURIString is idempotent.
func TestPropScrubRequestURINoLeakNoMutationAndIdempotent(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		m := NewMasker()
		secret := "sec_" + rapid.StringMatching(`[A-Za-z0-9 _/&=-]{6,20}`).Draw(t, "secret")
		m.Add(secret)

		liveSentinel := "LV" + rapid.StringMatching(`[A-Z0-9]{10}`).Draw(t, "live_sent")
		liveKey := rapid.SampledFrom([]string{
			"sk_live_" + liveSentinel,
			"rk_live_" + liveSentinel,
			"ghp_abcdefghij" + liveSentinel,
			"sk-abcdefghij" + liveSentinel,
		}).Draw(t, "live_key")

		qValSentinel := "QV" + rapid.StringMatching(`[A-Za-z0-9]{8,14}`).Draw(t, "qval")
		bareSentinel := "BR" + rapid.StringMatching(`[A-Za-z0-9]{8,14}`).Draw(t, "bare")
		userSentinel := "USR" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(t, "user")
		passSentinel := "PWD" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(t, "pass")

		// Build a query string mixing key=val, bare tokens, empty values, and
		// raw or percent-encoded secrets/live keys in keys.
		sep := rapid.SampledFrom([]string{"&", ";"}).Draw(t, "q_sep")
		qParts := []string{
			"token=" + qValSentinel,
			bareSentinel,
			"empty=",
			percentEncodeSome(t, secret, true) + "=1",
			percentEncodeSome(t, liveKey, true) + "=2",
		}
		rawQuery := strings.Join(qParts, sep)

		var u *url.URL
		opaqueMode := rapid.Bool().Draw(t, "opaque_mode")
		if opaqueMode {
			encodedSec := percentEncodeSome(t, secret, false)
			encodedLive := percentEncodeSome(t, liveKey, false)
			opaque := fmt.Sprintf("//%s:%s@example.test/v1/%s/%s", userSentinel, passSentinel, encodedSec, encodedLive)
			if rapid.Bool().Draw(t, "embedded_q") {
				opaque += "?emb=" + qValSentinel
			}
			u = &url.URL{
				Scheme:     "http",
				Opaque:     opaque,
				RawQuery:   rawQuery,
				ForceQuery: rapid.Bool().Draw(t, "force_q"),
			}
		} else {
			rawPath := fmt.Sprintf("/api/%s/%s/items", percentEncodeSome(t, secret, false), percentEncodeSome(t, liveKey, false))
			u = &url.URL{
				Scheme:     "http",
				Host:       "example.test",
				User:       url.UserPassword(userSentinel, passSentinel),
				Path:       fmt.Sprintf("/api/%s/%s/items", secret, liveKey),
				RawPath:    rawPath,
				RawQuery:   rawQuery,
				ForceQuery: rapid.Bool().Draw(t, "force_q"),
			}
		}

		// Snapshot every field of u before scrubbing to verify non-mutation.
		before := *u
		var beforeUser string
		if u.User != nil {
			beforeUser = u.User.String()
		}

		got := m.ScrubRequestURI(u)

		if u.Scheme != before.Scheme || u.Opaque != before.Opaque || u.Host != before.Host ||
			u.Path != before.Path || u.RawPath != before.RawPath ||
			u.RawQuery != before.RawQuery || u.ForceQuery != before.ForceQuery {
			t.Fatalf("ScrubRequestURI mutated url.URL: before=%+v after=%+v", before, *u)
		}
		if u.User != nil && u.User.String() != beforeUser {
			t.Fatalf("ScrubRequestURI mutated url.User: before=%q after=%q", beforeUser, u.User.String())
		}

		// Zero leak checks (raw and unescaped).
		decoded := unescapePercent(got, false)
		for _, forbidden := range []string{secret, liveKey, liveSentinel, qValSentinel, bareSentinel, userSentinel, passSentinel} {
			if strings.Contains(got, forbidden) || strings.Contains(decoded, forbidden) {
				t.Fatalf("ScrubRequestURI leaked %q in %q (decoded %q)", forbidden, got, decoded)
			}
		}
		if pat, ok := DetectLiveKey(got); ok {
			t.Fatalf("live key pattern %q survived in %q", pat, got)
		}

		// Idempotence on the scrubbed output.
		if again := m.ScrubRequestURIString(got); again != got {
			t.Fatalf("ScrubRequestURIString not idempotent:\n  first:  %q\n  second: %q", got, again)
		}
	})
}

// Intent: ScrubRequestURIString never panics on arbitrary strings, is
// idempotent, and leaves no surviving live keys.
func TestPropScrubRequestURIStringArbitraryIdempotent(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		m := NewMasker()
		secret := "tok_" + rapid.StringMatching(`[A-Za-z0-9_-]{6,16}`).Draw(t, "secret")
		m.Add(secret)

		raw := rapid.StringN(0, 160, 160).Draw(t, "raw_uri")
		if rapid.Bool().Draw(t, "inject_secret") {
			raw = raw + "/" + secret + "?a=b"
		}

		once := m.ScrubRequestURIString(raw)
		twice := m.ScrubRequestURIString(once)
		if twice != once {
			t.Fatalf("ScrubRequestURIString not idempotent for %q:\n  once:  %q\n  twice: %q", raw, once, twice)
		}
		if strings.Contains(once, secret) {
			t.Fatalf("ScrubRequestURIString leaked secret %q in %q", secret, once)
		}
		if pat, ok := DetectLiveKey(once); ok {
			t.Fatalf("live key pattern %q survived in %q", pat, once)
		}
	})
}
