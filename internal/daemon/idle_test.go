package daemon

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The approved idle policy retains real captures until the user clears them.
func TestIdlePreservesCapturedWebhook(t *testing.T) {
	const window = 250 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	d, err := Start(Options{HomeDir: t.TempDir(), IdleTimeout: window, ProxyPort: port})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Shutdown()
	d.proxySrv.RegisterWorktree("checkout", "sample", "feature")
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(d.Meta().ProxyPort), strings.NewReader(`{"event":"order.paid"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "inbox.feature.sample.localhost"
	req.URL.Path = "/webhook/orders"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("capture status %s", resp.Status)
	}
	select {
	case <-d.stopCh:
		t.Fatal("idle daemon discarded an unread capture")
	case <-time.After(3 * window):
	}
	msgs := d.sinkMgr.Messages("checkout")
	if len(msgs) != 1 || msgs[0].Body != `{"event":"order.paid"}` {
		t.Fatalf("inbox: %+v", msgs)
	}
	d.sinkMgr.Clear("checkout")
	select {
	case <-d.stopCh:
	case <-time.After(8 * window):
		t.Fatal("daemon did not idle after clearing inbox")
	}
}
