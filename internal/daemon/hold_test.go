package daemon

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/supervisor"
)

// Intent: a command's timeout is not held up by a daemon that stops answering
// once the command has started.
func TestHoldDoesNotWaitOnTheUpdate(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/exec/guard", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		_ = rc.Flush()
		in := bufio.NewReader(r.Body)
		if _, e := in.ReadString('\n'); e != nil {
			return
		}
		_, _ = w.Write([]byte("ok\n"))
		_ = rc.Flush()
		// Reads on, so nothing blocks, and answers no more.
		_, _ = io.Copy(io.Discard, in)
	})
	quiet := httptest.NewServer(mux)
	defer quiet.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hold, e := HoldExec(ctx, homeWith(t, quiet.URL))
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Close()
	if e := hold.Guard(supervisor.Owned{}); e != nil {
		t.Fatal(e)
	}
	if e := hold.Guard(supervisor.Owned{PID: 4242}); e != nil || ctx.Err() != nil {
		t.Fatalf("the update waited for an answer: %v, %v", e, ctx.Err())
	}
}

// homeWith is a state home whose daemon is the server at url.
func homeWith(t *testing.T, url string) string {
	t.Helper()
	home := t.TempDir()
	meta := `{"control_addr":"` + strings.TrimPrefix(url, "http://") + `","token":"t"}`
	if e := os.WriteFile(filepath.Join(home, "daemon.json"), []byte(meta), 0o600); e != nil {
		t.Fatal(e)
	}
	return home
}
