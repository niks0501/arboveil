package cli

import (
	"math"
	"sync"
	"unicode/utf8"

	"github.com/niks0501/arboveil/internal/redact"
)

const defaultMaxOutputBytes = 32 << 10

// minMargin covers live-key patterns, which match without being registered.
const minMargin = 512

const truncationMarker = "\n[... output truncated ...]\n"

// capture keeps the first and last bytes of one output stream, or all of it
// when limit is zero. A command that escaped its tree can still write while the
// result is read, hence the lock.
type capture struct {
	mu                 sync.Mutex
	limit, margin      int
	headKeep, tailKeep int
	head, tail         []byte
	total              int64
	// dropped follows the bytes that left the tail window.
	dropped redact.KeyRun
}

// newCapture keeps at most limit bytes of output. margin is kept beyond each cut
// so a secret split by it is never returned in part.
func newCapture(limit, longestSecret int) *capture {
	limit = min(limit, math.MaxInt32)
	return &capture{limit: limit, margin: max(longestSecret, minMargin), headKeep: limit - limit/2, tailKeep: limit / 2}
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	c.total += int64(n)
	if c.limit == 0 {
		c.head = append(c.head, p...)
		return n, nil
	}
	if room := c.limit + c.margin - len(c.head); room > 0 {
		c.head = append(c.head, p[:min(room, len(p))]...)
	}
	window := c.tailKeep + c.margin
	if skip := len(p) - window; skip > 0 {
		c.dropped.Feed(c.tail)
		c.dropped.Feed(p[:skip])
		c.tail, p = c.tail[:0], p[skip:]
	}
	c.tail = append(c.tail, p...)
	if len(c.tail) > 2*window {
		c.dropped.Feed(c.tail[:len(c.tail)-window])
		c.tail = append(c.tail[:0], c.tail[len(c.tail)-window:]...)
	}
	return n, nil
}

func (c *capture) result(masker *redact.Masker) (string, bool, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit == 0 || c.total <= int64(c.limit) {
		return masker.Scrub(string(c.head)), false, c.total
	}
	// Scrub first, then drop the margin, but only on a side that was cut mid-stream.
	// Cuts are placed in the raw bytes: redaction changes lengths.
	raw, end := string(c.head), len(c.head)
	if c.total > int64(len(c.head)) {
		// The last margin bytes may hold part of a split secret.
		end = max(0, len(raw)-c.margin)
		// A token longer than the margin may run on to what marks it as a key.
		if k := redact.TrailingKey(c.head); k > 0 {
			at, _ := masker.Cover(raw, len(raw)-k, len(raw))
			raw = raw[:at] + "[REDACTED]"
			if end > at {
				end = len(raw)
			}
		}
	}
	head, n := masker.ScrubCut(raw, end)
	n = max(0, min(n, c.headKeep))
	for n > 0 && n < len(head) && !utf8.RuneStart(head[n]) {
		n--
	}

	start := max(0, len(c.tail)-c.tailKeep-c.margin)
	window := string(c.tail[start:])
	cut := c.total > int64(len(window))
	// How much of the start could still hold part of a split secret.
	lead := 0
	if cut {
		lead = c.margin
		// A token longer than the margin may have lost the prefix that marks it.
		run := c.dropped
		run.Feed(c.tail[:start])
		if k := run.Continue(c.tail[start:]); k > 0 {
			_, k = masker.Cover(window, 0, k)
			window = "[REDACTED]" + window[k:]
			if lead = max(0, c.margin-k); lead > 0 {
				lead += len("[REDACTED]")
			}
		}
	}
	tail, from := masker.ScrubCut(window, lead)
	from = max(from, len(tail)-c.tailKeep)
	for from < len(tail) && !utf8.RuneStart(tail[from]) {
		from++
	}
	return head[:n] + truncationMarker + tail[from:], true, c.total
}
