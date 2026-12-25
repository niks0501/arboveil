// Package redisdb speaks just enough RESP2 to probe and empty one numbered
// database of a local Redis server.
package redisdb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// One deadline covers dialing and every command, so a hung server cannot stall clean.
const timeout = 500 * time.Millisecond

// ErrRefused is the server's own answer that it cannot select the database, as
// a Cluster or a server with fewer databases does.
var ErrRefused = errors.New("redis refused the database")

// Target names one database; Flush and Probe accept only loopback hosts and 1..15.
type Target struct {
	Endpoint           string // host:port
	Username, Password string
	DB                 int
}

// Probe reports whether the server lets a client select the database.
func Probe(ctx context.Context, t Target) error { return run(ctx, t) }

// Flush empties the database and no other.
func Flush(ctx context.Context, t Target) error { return run(ctx, t, "FLUSHDB", "ASYNC") }

// Loopback reports whether endpoint is a literal loopback address, which is all
// this package will dial.
func Loopback(endpoint string) bool {
	host, _, err := net.SplitHostPort(endpoint)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

func run(ctx context.Context, t Target, then ...string) error {
	// Database 0 belongs to the main checkout.
	if t.DB < 1 || t.DB > 15 {
		return fmt.Errorf("refusing redis database %d outside 1..15", t.DB)
	}
	if !Loopback(t.Endpoint) {
		return fmt.Errorf("refusing redis server %s: not loopback", t.Endpoint)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.Endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	reply := bufio.NewReader(conn)
	if t.Password != "" {
		auth := []string{"AUTH", t.Password}
		if t.Username != "" {
			auth = []string{"AUTH", t.Username, t.Password}
		}
		if err := send(conn, reply, auth); err != nil {
			return err
		}
	}
	if err := send(conn, reply, []string{"SELECT", strconv.Itoa(t.DB)}); err != nil {
		// "ERR" covers cluster mode and an index out of range; NOAUTH and LOADING say nothing about databases.
		if strings.HasPrefix(err.Error(), "redis: ERR ") {
			return fmt.Errorf("%w: %v", ErrRefused, err)
		}
		return err
	}
	if len(then) == 0 {
		return nil
	}
	return send(conn, reply, then)
}

// send writes one command and expects a simple-string reply, which is all that
// AUTH, SELECT and FLUSHDB return.
func send(w io.Writer, r *bufio.Reader, args []string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "+") {
		return nil
	}
	return fmt.Errorf("redis: %s", strings.TrimPrefix(line, "-"))
}
