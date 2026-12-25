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

// capture keeps the first and last bytes of one output stream. A command that
// escaped its tree can still write while the result is read, hence the lock.
type capture struct {
	mu                 sync.Mutex
	limit, margin      int
	headKeep, tailKeep int
	head, tail         []byte
	total              int64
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
	c.total += int64(len(p))
	if room := c.limit + c.margin - len(c.head); room > 0 {
		c.head = append(c.head, p[:min(room, len(p))]...)
	}
	window := c.tailKeep + c.margin
	c.tail = append(c.tail, p[max(0, len(p)-window):]...)
	if len(c.tail) > 2*window {
		c.tail = append(c.tail[:0], c.tail[len(c.tail)-window:]...)
	}
	return len(p), nil
}

// result returns the redacted output, whether bytes were left out, and how many
// bytes the command wrote.
func (c *capture) result(masker *redact.Masker) (string, bool, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total <= int64(c.limit) {
		return masker.Scrub(string(c.head)), false, c.total
	}
	// Scrub first, then drop the margin on the side that was cut mid-stream.
	head := masker.Scrub(string(c.head))
	n := max(0, min(c.headKeep, len(head)-c.margin))
	for n > 0 && n < len(head) && !utf8.RuneStart(head[n]) {
		n--
	}
	tail := masker.Scrub(string(c.tail[max(0, len(c.tail)-c.tailKeep-c.margin):]))
	from := min(len(tail), max(c.margin, len(tail)-c.tailKeep))
	for from < len(tail) && !utf8.RuneStart(tail[from]) {
		from++
	}
	return head[:n] + truncationMarker + tail[from:], true, c.total
}
