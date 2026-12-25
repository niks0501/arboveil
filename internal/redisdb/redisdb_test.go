package redisdb

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// serve is a loopback RESP2 server answering each command with reply's line.
// The channel yields the commands of one connection after it closes.
func serve(t *testing.T, reply func(cmd []string) string) (string, chan []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	seen := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		var commands []string
		defer func() { seen <- commands }()
		number := func() int {
			line, err := r.ReadString('\n')
			if err != nil {
				return -1
			}
			n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
			return n
		}
		for {
			count := number()
			if count < 0 {
				return
			}
			cmd := make([]string, count)
			for i := range cmd {
				b := make([]byte, number()+2)
				if _, err := io.ReadFull(r, b); err != nil {
					return
				}
				cmd[i] = string(b[:len(b)-2])
			}
			commands = append(commands, strings.Join(cmd, " "))
			if line := reply(cmd); line != "" {
				io.WriteString(conn, line+"\r\n")
			}
		}
	}()
	return ln.Addr().String(), seen
}

// Intent (20+ parallel worktrees without Redis collisions): flush authenticates, selects the leased database and empties
// only that one.
func TestFlushSelectsThenEmptiesOneDatabase(t *testing.T) {
	addr, seen := serve(t, func([]string) string { return "+OK" })
	if err := Flush(t.Context(), Target{Endpoint: addr, Username: "app", Password: "p w", DB: 7}); err != nil {
		t.Fatal(err)
	}
	if got, want := <-seen, []string{"AUTH app p w", "SELECT 7", "FLUSHDB ASYNC"}; !slices.Equal(got, want) {
		t.Fatalf("commands %q, want %q", got, want)
	}
}

// Intent (20+ parallel worktrees without Redis collisions): a refused SELECT never reaches FLUSHDB, which would empty
// database 0, and only an "ERR" answer is read as a server without that database.
func TestRefusedSelectSendsNothingElse(t *testing.T) {
	for _, c := range []struct {
		reply   string
		refused bool
	}{
		{"-ERR SELECT is not allowed in cluster mode", true},
		{"-ERR DB index is out of range", true},
		{"-NOAUTH Authentication required.", false},
	} {
		addr, seen := serve(t, func([]string) string { return c.reply })
		err := Flush(t.Context(), Target{Endpoint: addr, DB: 2})
		if err == nil || errors.Is(err, ErrRefused) != c.refused {
			t.Errorf("%s: err %v, refused want %v", c.reply, err, c.refused)
		}
		if got := <-seen; !slices.Equal(got, []string{"SELECT 2"}) {
			t.Errorf("%s: commands %q", c.reply, got)
		}
	}
}

// Intent (20+ parallel worktrees without Redis collisions): database 0, numbers past 15 and other hosts are refused.
func TestFlushRefusesOtherDatabasesAndHosts(t *testing.T) {
	addr, seen := serve(t, func([]string) string { return "+OK" })
	_, port, _ := net.SplitHostPort(addr)
	for _, target := range []Target{
		{Endpoint: addr, DB: 0},
		{Endpoint: addr, DB: 16},
		{Endpoint: net.JoinHostPort("0.0.0.0", port), DB: 1},
		{Endpoint: net.JoinHostPort("localhost", port), DB: 1},
		{Endpoint: "192.0.2.1:6379", DB: 1},
	} {
		err := Flush(t.Context(), target)
		if err == nil || !strings.HasPrefix(err.Error(), "refusing ") {
			t.Errorf("%+v: %v", target, err)
		}
	}
	select {
	case got := <-seen:
		t.Fatalf("server was reached: %q", got)
	default:
	}
}

// Intent (20+ parallel worktrees without Redis collisions): a server that never answers cannot stall clean.
func TestFlushGivesUpOnASilentServer(t *testing.T) {
	addr, _ := serve(t, func([]string) string { return "" })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := Flush(ctx, Target{Endpoint: addr, DB: 1}); err == nil {
		t.Fatal("expected a timeout")
	}
	// Far above the 500ms deadline and far below the caller's ten seconds.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("gave up after %v", elapsed)
	}
}

// Intent (database 0 and credentials stay safe): only an exact +OK lets the flush
// go on, and an error never repeats what the server sent.
func TestOnlyExactOKFlushes(t *testing.T) {
	for _, reply := range []string{"+QUEUED", "+OK but no", "-ERR unknown command 'AUTH', with args 'hunter2'", "-hunter2", "+" + strings.Repeat("x", 4096)} {
		addr, seen := serve(t, func([]string) string { return reply })
		err := Flush(t.Context(), Target{Endpoint: addr, DB: 2})
		if err == nil || strings.Contains(err.Error(), "hunter2") || len(err.Error()) > 200 {
			t.Errorf("%.40s: err %v", reply, err)
		}
		if got := <-seen; !slices.Equal(got, []string{"SELECT 2"}) {
			t.Errorf("%.40s: commands %q", reply, got)
		}
	}
}
