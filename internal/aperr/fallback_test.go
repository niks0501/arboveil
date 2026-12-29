package aperr_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
)

// A tooling failure must not hide the ownership refusal that accompanied it.
func TestToolingCannotMaskRefusal(t *testing.T) {
	refusal := aperr.New("SHADOW_DB_NOT_OWNED", "shadow was replaced", "inspect the shadow")
	startup := aperr.New("STARTUP_FAILED", "startup failed", "inspect the logs")
	for _, err := range []error{aperr.Wrap(refusal, "DAEMON_ERROR", "setup failed", "retry"), errors.Join(startup, fmt.Errorf("hydrate: %w", refusal))} {
		if got := aperr.From(err); got != refusal {
			t.Errorf("lost ownership error: %v", got)
		}
	}
	if got := aperr.From(errors.Join(startup, errors.New("connection lost"))); got != startup || !aperr.Classify(got.Code).FallbackSafe {
		t.Fatalf("ordinary startup lost fallback: %v", got)
	}
}
