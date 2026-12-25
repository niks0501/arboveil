package cli

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/niks0501/arboveil/internal/redact"
)

// Intent: exec --json never prints a registered secret, including one that the
// output cap cuts in half.
func TestCaptureRedactsSecretsAtTheCuts(t *testing.T) {
	const secret = "correct-horse-battery-staple-4471"
	masker := redact.NewMasker()
	masker.Add(secret)
	const limit = 64
	for offset := range 2 * limit {
		c := newCapture(limit, masker.LongestSecret())
		// Small writes, as a pipe delivers them, across both the head and tail cuts.
		output := strings.Repeat(".", offset) + secret + strings.Repeat(".", 3000) + secret + strings.Repeat(".", offset)
		for len(output) > 0 {
			n := min(7, len(output))
			_, _ = c.Write([]byte(output[:n]))
			output = output[n:]
		}
		got, cut, _ := c.result(masker)
		if !cut || strings.Contains(got, "correct") || strings.Contains(got, "4471") || strings.Contains(got, "horse") || strings.Contains(got, "staple") {
			t.Fatalf("offset %d leaked part of the secret: %q", offset, got)
		}
	}

	// Redaction shortens a stream full of secrets so much that the raw end of
	// each window would otherwise land inside the kept bytes.
	const wide = 2000
	for offset := range len(secret) {
		c := newCapture(wide, masker.LongestSecret())
		_, _ = c.Write([]byte(strings.Repeat(".", offset) + strings.Repeat(secret, 500) + strings.Repeat(".", offset)))
		got, _, _ := c.result(masker)
		if strings.Contains(got, "correct") || strings.Contains(got, "4471") || strings.Contains(got, "horse") || strings.Contains(got, "staple") {
			t.Fatalf("offset %d leaked part of a repeated secret: %q", offset, got)
		}
	}
}

// Intent: an unregistered live key longer than the margin is not exposed by the
// cut that removes its prefix.
func TestCaptureRedactsLongLiveKeysAtTheCuts(t *testing.T) {
	key := "sk_live_" + strings.Repeat("Z", 1500)
	for _, chunk := range []int{7, 4096} {
		c := newCapture(64, 0)
		for output := strings.Repeat(". ", 2000) + key; output != ""; {
			n := min(chunk, len(output))
			_, _ = c.Write([]byte(output[:n]))
			output = output[n:]
		}
		got, cut, _ := c.result(redact.NewMasker())
		if !cut || strings.Contains(got, "ZZZZ") {
			t.Fatalf("chunks of %d exposed the key: %q", chunk, got)
		}
	}
}

// Task intent: a truncated result keeps the real end of the output; only a token
// that starts like a live key is redacted at the cut.
func TestCaptureKeepsTailOfOrdinaryLongTokens(t *testing.T) {
	c := newCapture(64, 0)
	if _, err := c.Write([]byte("task-" + strings.Repeat("a", 1000) + " TAIL")); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.result(redact.NewMasker()); !strings.HasSuffix(got, "aaa TAIL") {
		t.Fatalf("lost the end of the output: %q", got)
	}
	c = newCapture(64, 0)
	if _, err := c.Write([]byte("sk_live_" + strings.Repeat("a", 1000) + " TAIL")); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.result(redact.NewMasker()); !strings.HasSuffix(got, " TAIL") || strings.Contains(got[len(got)-30:], "aaa") {
		t.Fatalf("redacted key: %q", got)
	}
}

// Intent: a registered secret that ends inside a live key leaves none of the key
// behind, whichever cut falls in it.
func TestCaptureRedactsAKeyOverlappingASecret(t *testing.T) {
	const secret = "correct horse sk_live_123456"
	rest, gap := strings.Repeat("Z", 12), strings.Repeat(" ", 2000)
	for name, output := range map[string]string{
		"head":  secret + rest + " " + gap,
		"tail":  gap + " " + secret + rest,
		"whole": secret + rest,
	} {
		masker := redact.NewMasker()
		masker.Add(secret)
		c := newCapture(64, masker.LongestSecret())
		_, _ = c.Write([]byte(output))
		if got, _, _ := c.result(masker); strings.Contains(got, "ZZZZ") || strings.Contains(got, "horse") {
			t.Errorf("%s: exposed part of the key: %q", name, got)
		}
	}
}

// Intent: a key cut by the end of the head, before what marks it as one, is not
// exposed.
func TestCaptureRedactsLongLiveKeysAtTheHeadCut(t *testing.T) {
	c := newCapture(64, 0)
	key := "SG." + strings.Repeat("Z", 700) + "." + strings.Repeat("Y", 20)
	if _, err := c.Write([]byte(key + strings.Repeat(" .", 1000))); err != nil {
		t.Fatal(err)
	}
	got, cut, _ := c.result(redact.NewMasker())
	if !cut || strings.Contains(got, "ZZZZ") || !strings.HasPrefix(got, "[REDACTED]") {
		t.Fatalf("exposed the key: %q", got)
	}
}

// Intent: a live key that starts in the kept head and runs past everything
// kept after it is not exposed at the other end.
func TestCaptureRedactsALiveKeyStartingInTheHead(t *testing.T) {
	for _, chunk := range []int{7, 4096} {
		c := newCapture(64, 0)
		for output := "sk_live_" + strings.Repeat("Z", 1500); output != ""; {
			n := min(chunk, len(output))
			_, _ = c.Write([]byte(output[:n]))
			output = output[n:]
		}
		if got, cut, _ := c.result(redact.NewMasker()); !cut || strings.Contains(got, "ZZZZ") {
			t.Fatalf("chunks of %d exposed the key: %q", chunk, got)
		}
	}
}

// Task intent: a truncated result keeps the end of the output even when
// redaction shortens what was kept around it.
func TestCaptureKeepsTailAfterRedaction(t *testing.T) {
	c := newCapture(64, 0)
	if _, err := c.Write([]byte(strings.Repeat(" ", 2000) + "sk_live_" + strings.Repeat("a", 100) + " TAIL")); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.result(redact.NewMasker()); !strings.HasSuffix(got, "[REDACTED] TAIL") {
		t.Fatalf("lost the end of the output: %q", got)
	}
}

// Task intent: a registered secret that contains the start of a live key stays
// whole-redacted when the cap cuts that key.
func TestCaptureRedactsSecretHoldingAKeyAtTheCuts(t *testing.T) {
	const secret = "correct horse sk_live_123456"
	masker := redact.NewMasker()
	masker.Add(secret)
	masker.Add("ZZZZ horse battery")
	for name, output := range map[string]string{
		"head": secret + strings.Repeat("Z", 1000) + strings.Repeat(" .", 2000),
		// The secret ends a long key, and only its end is within the cap.
		"tail": strings.Repeat(". ", 2000) + "sk_live_" + strings.Repeat("Z", 1000) + " horse battery",
	} {
		c := newCapture(64, masker.LongestSecret())
		_, _ = c.Write([]byte(output))
		if got, cut, _ := c.result(masker); !cut || strings.Contains(got, "correct") || strings.Contains(got, "horse") {
			t.Fatalf("%s: exposed the secret: %q", name, got)
		}
	}
}

// Intent: each stream's output is stored once, however it arrives.
func TestCaptureStoresOutputOnce(t *testing.T) {
	const limit = 32 << 10
	for _, chunk := range []int{7, 8 << 10, 1 << 20} {
		c := newCapture(limit, 0)
		for c.total < 4*limit {
			_, _ = c.Write(make([]byte, chunk))
		}
		// The bytes returned, and beside each cut the room to redact across it.
		if bound := limit + 2*minMargin; cap(c.buf) > bound {
			t.Fatalf("chunks of %d: %d bytes held, want at most %d", chunk, cap(c.buf), bound)
		}
	}
}

// Task intent: --max-output-bytes bounds the text returned, which masking a short
// secret or replacing bytes that are not UTF-8 makes longer than the output.
func TestCaptureBoundsTheTextItReturns(t *testing.T) {
	masker := redact.NewMasker()
	masker.Add("abcd")
	const limit = defaultMaxOutputBytes
	for name, output := range map[string]string{
		"redacted":  strings.Repeat("abcd", limit/4),
		"not UTF-8": strings.Repeat("\xff.", limit/2),
	} {
		c := newCapture(limit, masker.LongestSecret())
		_, _ = c.Write([]byte(output))
		got, cut, total := c.result(masker)
		if !cut || total != limit || len(got) > limit+len(truncationMarker) || !utf8.ValidString(got) || strings.Contains(got, "abcd") {
			t.Errorf("%s: %d bytes of %d, truncated %v", name, len(got), total, cut)
		}
	}
	full := newCapture(0, masker.LongestSecret())
	_, _ = full.Write([]byte(strings.Repeat("abcd", limit/4)))
	if got, cut, _ := full.result(masker); cut || got != strings.Repeat("[REDACTED]", limit/4) {
		t.Errorf("full output: %d bytes, truncated %v", len(got), cut)
	}
}
