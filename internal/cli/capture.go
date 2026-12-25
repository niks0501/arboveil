package cli

import (
	"math"
	"slices"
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
	// buf is everything written until it is full. From then on its first
	// headKeep+margin bytes stay and the rest is a ring of the latest ones, the
	// oldest at next.
	buf   []byte
	next  int
	total int64
	// dropped follows the head and then the bytes that left the ring.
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
		c.buf = append(c.buf, p...)
		return n, nil
	}
	full := c.limit + 2*c.margin
	if take := min(full-len(c.buf), len(p)); take > 0 {
		// Grown by hand, as append can take twice what the bound needs.
		if need := len(c.buf) + take; need > cap(c.buf) {
			c.buf = append(make([]byte, 0, min(max(2*cap(c.buf), need), full)), c.buf...)
		}
		c.buf, p = append(c.buf, p[:take]...), p[take:]
		// A key can start in the head and run past the ring, so it is followed
		// from the first byte.
		if len(c.buf) == full {
			c.dropped.Feed(c.buf[:c.headKeep+c.margin])
		}
	}
	if len(p) == 0 {
		return n, nil
	}
	ring := c.buf[c.headKeep+c.margin:]
	if skip := len(p) - len(ring); skip >= 0 {
		c.dropped.Feed(ring[c.next:])
		c.dropped.Feed(ring[:c.next])
		c.dropped.Feed(p[:skip])
		copy(ring, p[skip:])
		c.next = 0
		return n, nil
	}
	for len(p) > 0 {
		k := min(len(p), len(ring)-c.next)
		c.dropped.Feed(ring[c.next : c.next+k])
		copy(ring[c.next:], p[:k])
		p, c.next = p[k:], (c.next+k)%len(ring)
	}
	return n, nil
}

func (c *capture) result(masker *redact.Masker) (string, bool, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit == 0 || c.total <= int64(c.limit) {
		text, _ := masker.ScrubCut(string(c.buf), 0)
		return text, false, c.total
	}
	// The head and tail are cut from the whole output while it is all held.
	head, tail := c.buf, c.buf
	var run redact.KeyRun
	if c.total > int64(len(c.buf)) {
		run = c.dropped
		h := c.headKeep + c.margin
		head = c.buf[:h]
		tail = slices.Concat(c.buf[h+c.next:], c.buf[h:h+c.next])
	}
	if skip := len(tail) - c.tailKeep - c.margin; skip > 0 {
		run.Feed(tail[:skip])
		tail = tail[skip:]
	}
	// Scrub first, then drop the margin, but only on a side that was cut mid-stream.
	// Cuts are placed in the raw bytes: redaction changes lengths.
	raw, end := string(head), len(head)
	if c.total > int64(len(head)) {
		// The last margin bytes may hold part of a split secret.
		end = max(0, len(raw)-c.margin)
		// A token longer than the margin may run on to what marks it as a key.
		if k := redact.TrailingKey(head); k > 0 {
			at, _ := masker.Cover(raw, len(raw)-k, len(raw))
			raw = raw[:at] + "[REDACTED]"
			if end > at {
				end = len(raw)
			}
		}
	}
	first, n := masker.ScrubCut(raw, end)
	n = max(0, min(n, c.headKeep))
	for n > 0 && n < len(first) && !utf8.RuneStart(first[n]) {
		n--
	}

	window := string(tail)
	cut := c.total > int64(len(window))
	// How much of the start could still hold part of a split secret.
	lead := 0
	if cut {
		lead = c.margin
		// A token longer than the margin may have lost the prefix that marks it.
		if k := run.Continue(tail); k > 0 {
			_, k = masker.Cover(window, 0, k)
			window = "[REDACTED]" + window[k:]
			if lead = max(0, c.margin-k); lead > 0 {
				lead += len("[REDACTED]")
			}
		}
	}
	last, from := masker.ScrubCut(window, lead)
	from = max(from, len(last)-c.tailKeep)
	for from < len(last) && !utf8.RuneStart(last[from]) {
		from++
	}
	return first[:n] + truncationMarker + last[from:], true, c.total
}
