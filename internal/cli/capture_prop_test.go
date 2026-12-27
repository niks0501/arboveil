package cli

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

func genLiveKeyWithSentinel(t *rapid.T, idx int) (fullKey, sentinel string) {
	// Unique uppercase-plus-digits sentinel embedded inside each key so even a
	// partial fragment surviving a head/tail cut is caught.
	sentinel = fmt.Sprintf("K%02d%s", idx, rapid.StringMatching(`[A-Z0-9]{10}`).Draw(t, "key_sentinel"))
	kind := rapid.IntRange(0, 7).Draw(t, "key_kind")
	extraLen := rapid.IntRange(0, 40).Draw(t, "key_extra_len")
	// Occasionally stretch past minMargin (512) to exercise KeyRun across ring eviction.
	if rapid.Bool().Draw(t, "key_long") {
		extraLen = rapid.IntRange(minMargin+10, minMargin+200).Draw(t, "key_long_len")
	}
	pad := strings.Repeat("z", extraLen)
	switch kind {
	case 0:
		return "sk_live_" + pad + sentinel, sentinel
	case 1:
		return "rk_live_" + pad + sentinel, sentinel
	case 2:
		return "pk_live_" + pad + sentinel, sentinel
	case 3:
		// AWS access keys are fixed 20 chars: AKIA + 16 [0-9A-Z].
		suffix := rapid.StringMatching(`[A-Z0-9]{3}`).Draw(t, "aws_tail")
		return "AKIA" + sentinel + suffix, sentinel
	case 4:
		pfx := rapid.SampledFrom([]string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}).Draw(t, "gh_pfx")
		return pfx + "aaaaaaaa" + pad + sentinel, sentinel
	case 5:
		ch := rapid.SampledFrom([]string{"b", "a", "p", "r", "s"}).Draw(t, "slack_type")
		return "xox" + ch + "-" + pad + sentinel, sentinel
	case 6:
		return "SG.abcdefghijkl" + pad + "." + sentinel + "XY", sentinel
	default:
		proj := rapid.SampledFrom([]string{"", "proj-"}).Draw(t, "oai_proj")
		return "sk-" + proj + "aaaaaaaa" + pad + sentinel, sentinel
	}
}

// Intent: bounded stream capture never leaks registered secrets or live keys
// across head/tail cuts, keeps output within limit+len(truncationMarker) as
// valid UTF-8, bounds buffer capacity to limit+2*margin, and produces identical
// output regardless of write chunk sizes.
func TestPropCaptureRedactionBoundsAndChunkInvariance(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(16, 1024).Draw(t, "limit")
		masker := redact.NewMasker()

		numSecrets := rapid.IntRange(1, 3).Draw(t, "num_secrets")
		secrets := make([]string, numSecrets)
		for i := range numSecrets {
			// Prefixed so a random secret cannot collide with "[REDACTED]" or truncationMarker.
			sec := fmt.Sprintf("SEC%02d_%s", i, rapid.StringMatching(`[A-Za-z0-9_/-]{6,32}`).Draw(t, "secret"))
			secrets[i] = sec
			masker.Add(sec)
		}

		numKeys := rapid.IntRange(1, 2).Draw(t, "num_keys")
		liveKeys := make([]string, numKeys)
		keySentinels := make([]string, numKeys)
		for i := range numKeys {
			liveKeys[i], keySentinels[i] = genLiveKeyWithSentinel(t, i)
		}

		// Assemble a stream mixing valid UTF-8, invalid UTF-8 bytes, registered
		// secrets, and live keys placed across head, middle, and tail positions.
		var stream []byte
		segments := rapid.IntRange(4, 16).Draw(t, "segments")
		for range segments {
			choice := rapid.IntRange(0, 5).Draw(t, "seg_kind")
			switch choice {
			case 0:
				n := rapid.IntRange(1, 300).Draw(t, "ascii_len")
				ch := rapid.SampledFrom([]byte{'.', ' ', '\n', 'a', '0', '-', ':'}).Draw(t, "ascii_ch")
				stream = append(stream, strings.Repeat(string(ch), n)...)
			case 1:
				stream = append(stream, []byte(rapid.StringN(1, 64, 64).Draw(t, "utf8_noise"))...)
			case 2:
				bad := rapid.SliceOfN(rapid.Byte(), 1, 24).Draw(t, "raw_bytes")
				stream = append(stream, bad...)
			case 3:
				sec := rapid.SampledFrom(secrets).Draw(t, "pick_secret")
				stream = append(stream, sec...)
			default:
				k := rapid.SampledFrom(liveKeys).Draw(t, "pick_key")
				sep := rapid.SampledFrom([]string{" ", "\n", "=", ":", "\""}).Draw(t, "key_sep")
				stream = append(stream, sep...)
				stream = append(stream, k...)
				stream = append(stream, sep...)
			}
		}

		// Write once vs arbitrary random chunk boundaries.
		whole := newCapture(limit, masker.LongestSecret())
		if n, err := whole.Write(stream); err != nil || n != len(stream) {
			t.Fatalf("whole Write(%d) = (%d, %v)", len(stream), n, err)
		}

		chunked := newCapture(limit, masker.LongestSecret())
		for pos := 0; pos < len(stream); {
			step := rapid.IntRange(1, max(1, len(stream)/2)).Draw(t, "chunk_size")
			if rapid.Bool().Draw(t, "tiny_chunk") {
				step = rapid.IntRange(1, 13).Draw(t, "tiny_chunk_size")
			}
			end := min(len(stream), pos+step)
			if n, err := chunked.Write(stream[pos:end]); err != nil || n != end-pos {
				t.Fatalf("chunked Write(%d) = (%d, %v)", end-pos, n, err)
			}
			pos = end
		}

		gotWhole, cutWhole, totalWhole := whole.result(masker)
		gotChunked, cutChunked, totalChunked := chunked.result(masker)

		if gotWhole != gotChunked || cutWhole != cutChunked || totalWhole != totalChunked {
			t.Fatalf("chunk-size divergence:\n  whole:   cut=%v total=%d %q\n  chunked: cut=%v total=%d %q",
				cutWhole, totalWhole, gotWhole, cutChunked, totalChunked, gotChunked)
		}
		if totalWhole != int64(len(stream)) {
			t.Fatalf("total = %d, want %d", totalWhole, len(stream))
		}
		if !utf8.ValidString(gotWhole) {
			t.Fatalf("output is not valid UTF-8: %q", gotWhole)
		}
		if maxLen := limit + len(truncationMarker); len(gotWhole) > maxLen {
			t.Fatalf("len(output) = %d exceeds limit+marker (%d)", len(gotWhole), maxLen)
		}
		if maxCap := limit + 2*whole.margin; cap(whole.buf) > maxCap {
			t.Fatalf("whole cap(buf) = %d exceeds limit+2*margin (%d)", cap(whole.buf), maxCap)
		}
		if maxCap := limit + 2*chunked.margin; cap(chunked.buf) > maxCap {
			t.Fatalf("chunked cap(buf) = %d exceeds limit+2*margin (%d)", cap(chunked.buf), maxCap)
		}
		for _, sec := range secrets {
			if strings.Contains(gotWhole, sec) {
				t.Fatalf("registered secret %q leaked in output %q", sec, gotWhole)
			}
		}
		if pat, ok := redact.DetectLiveKey(gotWhole); ok {
			t.Fatalf("live key pattern %q survived in output %q", pat, gotWhole)
		}
		for _, sent := range keySentinels {
			if strings.Contains(gotWhole, sent) {
				t.Fatalf("live key fragment %q leaked across cut in output %q", sent, gotWhole)
			}
		}
	})
}

// Intent: KeyRun.Feed + Continue is invariant to arbitrary write chunk
// boundaries, continues live-key prefixes across cuts, and ignores word-joined
// false prefixes like "task-".
func TestPropKeyRunChunkInvariance(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		tokens := []string{
			" ", "\n", "=", "task-", "prefix_", "sk_live_", "rk_live_", "pk_live_",
			"AKIA", "ghp_", "xoxb-", "SG.", "sk-", "abc123", "-", ".",
		}
		var prefix []byte
		for range rapid.IntRange(1, 20).Draw(t, "prefix_parts") {
			prefix = append(prefix, rapid.SampledFrom(tokens).Draw(t, "tok")...)
		}
		keyTail := rapid.StringMatching(`[A-Za-z0-9_.-]{1,20}`).Draw(t, "key_tail")
		rest := []byte(keyTail + " " + rapid.StringMatching(`[A-Za-z0-9_.\- ]{0,20}`).Draw(t, "rest_after"))

		// Explicitly exercise a live-key prefix split across the cut as well as arbitrary prefixes.
		expectMatch := rapid.Bool().Draw(t, "force_key_prefix")
		if expectMatch {
			kp := rapid.SampledFrom([]string{"sk_live_", "rk_live_", "pk_live_", "AKIA", "ghp_", "xoxb-", "SG.", "sk-"}).Draw(t, "kp")
			prefix = append(prefix, ' ')
			prefix = append(prefix, kp...)
		}

		var whole redact.KeyRun
		whole.Feed(prefix)
		want := whole.Continue(rest)

		var chunked redact.KeyRun
		for pos := 0; pos < len(prefix); {
			step := rapid.IntRange(1, 7).Draw(t, "step")
			end := min(len(prefix), pos+step)
			chunked.Feed(prefix[pos:end])
			pos = end
		}
		got := chunked.Continue(rest)

		if got != want {
			t.Fatalf("KeyRun.Continue diverged: whole=%d chunked=%d (prefix=%q rest=%q)", want, got, prefix, rest)
		}
		if got < 0 || got > len(rest) {
			t.Fatalf("KeyRun.Continue = %d out of range [0, %d]", got, len(rest))
		}
		if expectMatch && got != len(keyTail) {
			t.Fatalf("KeyRun.Continue(%q) after live-key prefix %q = %d, want %d", rest, prefix, got, len(keyTail))
		}
		trail := redact.TrailingKey(prefix)
		if trail < 0 || trail > len(prefix) {
			t.Fatalf("TrailingKey = %d out of range [0, %d]", trail, len(prefix))
		}
		if expectMatch && trail == 0 {
			t.Fatalf("TrailingKey(%q) = 0 after live-key prefix", prefix)
		}
	})
}
