package testprop

import (
	"flag"
	"os"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// DefaultSeed pins rapid's PRNG for deterministic PR runs unless overridden by
// RAPID_SEED or -rapid.seed (set RAPID_SEED=0 for a fresh random seed).
const DefaultSeed = "20261227"

var configureOnce sync.Once

// Check runs a rapid property with a deterministic default seed and rapid's
// default 100-check PR budget while honoring -rapid.seed, RAPID_SEED,
// -rapid.checks, and RAPID_CHECKS.
func Check(t *testing.T, prop func(*rapid.T)) {
	t.Helper()
	configureOnce.Do(func() {
		setFlags := map[string]bool{}
		flag.Visit(func(f *flag.Flag) {
			setFlags[f.Name] = true
		})
		if _, hasEnv := os.LookupEnv("RAPID_SEED"); !hasEnv && !setFlags["rapid.seed"] {
			_ = flag.Set("rapid.seed", DefaultSeed)
		}
		if _, hasEnv := os.LookupEnv("RAPID_NOFAILFILE"); !hasEnv && !setFlags["rapid.nofailfile"] {
			_ = flag.Set("rapid.nofailfile", "true")
		}
	})
	rapid.Check(t, prop)
}
