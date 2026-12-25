package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
)

// Intent: a daemon too old to filter or wait is refused, rather than answering
// with everything at once as if it had.
func TestOlderDaemonRefusesFiltersAndWait(t *testing.T) {
	// The release before this one wrote protocol 2.
	c := &Client{meta: Meta{ControlAddr: "127.0.0.1:1", Protocol: 2}, http: &http.Client{}}
	for _, f := range []Filter{{Grep: "cart"}, {Wait: time.Second}} {
		_, _, err := c.Logs(context.Background(), "wt", "", 100, false, f)
		if err == nil || aperr.From(err).Code != "DAEMON_OUTDATED" {
			t.Errorf("%+v: %v", f, err)
		}
	}
}
