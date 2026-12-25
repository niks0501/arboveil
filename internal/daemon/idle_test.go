package daemon

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The approved idle policy retains real captures until the user reads them.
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
	msgs := d.sinkMgr.ReadMessages("checkout")
	if len(msgs) != 1 || msgs[0].Body != `{"event":"order.paid"}` {
		t.Fatalf("inbox: %+v", msgs)
	}
	select {
	case <-d.stopCh:
	case <-time.After(8 * window):
		t.Fatal("daemon did not idle after reading inbox")
	}
}

// An explicit daemon stop closes the active exec lease before draining the HTTP server.
func TestShutdownReleasesExecHold(t *testing.T) {
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	home := t.TempDir()
	d, e := Start(Options{HomeDir: home, ProxyPort: port})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hold, e := HoldExec(ctx, home)
	if e != nil {
		t.Fatal(e)
	}
	defer hold.Close()
	go d.Shutdown()
	select {
	case <-d.stopCh:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited for an active exec hold")
	}
	if _, e = io.ReadAll(hold.in); e != nil {
		t.Fatalf("exec hold did not end cleanly: %v", e)
	}
}
