package supervisor

import (
	"strconv"
	"strings"
	"testing"
)

// Intent: what is kept of an ended session is capped at 200 lines per service,
// so that stopped worktrees cost the daemon little memory.
func TestRetiredLogRingKeepsTheLast200Lines(t *testing.T) {
	ring := &logRing{}
	for i := 1; i <= 750; i++ {
		ring.append(LogLine{Line: strconv.Itoa(i)})
	}
	ring.retire()
	// A stopped process's pipe may still be draining.
	ring.append(LogLine{Line: strings.Repeat("x", 1<<20)})

	got := ring.tail(0, false)
	if len(got) != 200 || got[0].Line != "552" || got[198].Line != "750" {
		t.Fatalf("kept %d lines, from %q to %q", len(got), got[0].Line, got[len(got)-2].Line)
	}
	if n := len(got[199].Line); n > 2100 {
		t.Fatalf("a late line kept %d bytes", n)
	}
}
