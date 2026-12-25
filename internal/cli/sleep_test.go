package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

// Phase 2: the proxy must wake one stack for a burst, keep upgrades alive,
// and preserve the isolated database and environment until an explicit down.
func TestPreviewSleepAndWake(t *testing.T) {
	if _, e := exec.LookPath("node"); e != nil {
		t.Skip("Node required for preview")
	}
	s := &stack{home: t.TempDir(), root: t.TempDir(), wt: filepath.Join(t.TempDir(), "cart"), port: pickFreePort(t)}
	runGitClean(t, s.root, "init", "-b", "main")
	mustWriteFile(t, filepath.Join(s.root, "arboveil.toml"), `version=2
project="shop"
idle_sleep="350ms"
[env]
files=[".env"]
[services.web]
cmd="node server.js"
route="/"
ready="tcp://127.0.0.1:${PORT}"
[database]
mode="sqlite-backup"
golden_path="shop.sqlite"
[deps]
strategy="none"
`)
	mustWriteFile(t, filepath.Join(s.root, "server.js"), `const fs=require('fs'),crypto=require('crypto');
const app=require('http').createServer((req,res)=>{
 if(req.url==='/orders'){console.error('orders ledger unavailable');res.writeHead(500);return res.end('offline')}
 res.end(String(process.pid));
});
app.on('upgrade',(req,socket)=>{
 const accept=crypto.createHash('sha1').update(req.headers['sec-websocket-key']+'258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64');
 socket.write(['HTTP/1.1 101 Switching Protocols','Connection: Upgrade','Upgrade: websocket','Sec-WebSocket-Accept: '+accept,'',''].join(String.fromCharCode(13,10)));
 socket.write(Buffer.from([129,2,111,107]));socket.on('error',()=>{});
 socket.once('data',frame=>{if(frame[0]===136) socket.end(Buffer.from([136,0]))});
});
app.listen(+process.env.PORT,'127.0.0.1',()=>fs.appendFileSync('starts',process.pid+' '));`)
	mustWriteFile(t, filepath.Join(s.root, ".env"), "DB_DATABASE=shop.sqlite\n")
	golden, e := sql.Open("sqlite", filepath.Join(s.root, "shop.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = golden.Exec("CREATE TABLE cart (sku TEXT)"); e != nil {
		t.Fatal(e)
	}
	golden.Close()
	runGitClean(t, s.root, "add", "arboveil.toml", "server.js")
	runGitClean(t, s.root, "commit", "-m", "shop")
	runGitClean(t, s.root, "worktree", "add", "-b", "cart", s.wt)
	s.start(t)
	defer s.server.Shutdown()
	first := s.run(t, "up").Services[0]
	wt, e := gitwt.Detect(s.wt)
	if e != nil {
		t.Fatal(e)
	}
	client, _, e := daemon.Connect(s.home)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	fleet, e := daemon.Worktrees(ctx, s.home, s.port, daemon.Query{Path: wt.WorktreePath})
	if e != nil {
		t.Fatal(e)
	}
	dbPath := fleet.Worktrees[0].DBPath
	cart, e := sql.Open("sqlite", dbPath)
	if e != nil {
		t.Fatal(e)
	}
	defer cart.Close()
	if _, e = cart.Exec("INSERT INTO cart VALUES ('book')"); e != nil {
		t.Fatal(e)
	}
	read := func(name string) []byte {
		b, e := os.ReadFile(filepath.Join(s.wt, name))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	env := read(".env")
	addr := "127.0.0.1:" + strconv.Itoa(s.port)
	host := wt.Slug + ".shop.localhost"
	get := func(domain, accept string) (int, string) {
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/", nil)
		req.Host = domain
		req.Header.Set("Accept", accept)
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			return 0, e.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	asleep := func() {
		t.Helper()
		for {
			services, e := client.Services(ctx, s.wt)
			if e != nil {
				t.Fatal(e)
			}
			if len(services) == 0 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("preview did not sleep")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/orders", nil)
	req.Host = host
	failed, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	failed.Body.Close()
	if failed.StatusCode != 500 {
		t.Fatalf("expected orders error: %d", failed.StatusCode)
	}
	asleep()
	traces, _, e := client.Trace(ctx, s.wt, true, 1, daemon.Filter{})
	if e != nil || len(traces) != 1 || !strings.Contains(strings.Join(traces[0].StderrLines, " "), "orders ledger unavailable") {
		t.Fatalf("sleep lost error diagnostics: %v %v", traces, e)
	}
	t.Log("pre-sleep 500 retained its orders ledger stderr")
	_, page := get("localhost", "text/html")
	_, raw := get("localhost", "application/json")
	var data struct {
		Routes []struct{ State, Origin string }
	}
	if !strings.Contains(page, "sleeping") || !strings.Contains(page, host) || json.Unmarshal([]byte(raw), &data) != nil || len(data.Routes) != 1 || data.Routes[0].State != "sleeping" || data.Routes[0].Origin != "http://"+host+":"+strconv.Itoa(s.port) {
		t.Fatalf("fleet: %s %s", page, raw)
	}
	burst := func() string {
		var wg sync.WaitGroup
		ids := make([]string, 16)
		for i := range ids {
			wg.Go(func() {
				code, id := get(host, "*/*")
				if code != 200 {
					t.Errorf("wake: %d %s", code, id)
				}
				ids[i] = id
			})
		}
		wg.Wait()
		for _, id := range ids {
			if id != ids[0] {
				t.Fatalf("multiple backends: %v", ids)
			}
		}
		return ids[0]
	}
	second := burst()
	if second == strconv.Itoa(first.PID) || len(strings.Fields(string(read("starts")))) != 2 {
		t.Fatalf("expected a single new service: %s", read("starts"))
	}
	t.Logf("idle removed service %d; 16 requests reached one new PID %s", first.PID, second)
	asleep()
	conn, e := net.DialTimeout("tcp", addr, 2*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", host)
	br := bufio.NewReader(conn)
	resp, e := http.ReadResponse(br, nil)
	if e != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, e)
	}
	frame := make([]byte, 4)
	if _, e = io.ReadFull(br, frame); e != nil || !bytes.Equal(frame, []byte{129, 2, 'o', 'k'}) {
		t.Fatalf("frame %v %v", frame, e)
	}
	select {
	case <-time.After(700 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	third := burst()
	if third == second || len(strings.Fields(string(read("starts")))) != 3 {
		t.Fatal("upgrade did not hold the preview awake")
	}
	if _, e = conn.Write([]byte{136, 128, 1, 2, 3, 4}); e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadFull(br, frame[:2]); e != nil || frame[0] != 136 {
		t.Fatal("missing WebSocket close", e)
	}
	conn.Close()
	var sku string
	if e = cart.QueryRow("SELECT sku FROM cart").Scan(&sku); e != nil || sku != "book" || !bytes.Equal(env, read(".env")) {
		t.Fatal("lost preview state", e)
	}
	t.Logf("WebSocket woke PID %s, received ok and held it across two idle windows; cart=%s and .env unchanged", third, sku)
	asleep()
	script := filepath.Join(s.wt, "server.js")
	if e = os.Rename(script, script+".off"); e != nil {
		t.Fatal(e)
	}
	if code, _ := get(host, "*/*"); code != 503 {
		t.Fatalf("failed wake returned %d", code)
	}
	if e = os.Rename(script+".off", script); e != nil {
		t.Fatal(e)
	}
	if code, _ := get(host, "*/*"); code != 200 {
		t.Fatalf("retry returned %d", code)
	}
	s.run(t, "down")
	if code, _ := get(host, "*/*"); code != 502 {
		t.Fatalf("down returned %d", code)
	}
	t.Log("failed wake returned 503; repaired wake 200; explicit down stayed stopped at 502")
}
