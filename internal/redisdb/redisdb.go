// Package redisdb speaks just enough RESP2 to probe, survey and empty the
// numbered databases of a local Redis server.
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

// Server text is never repeated: an error reply can echo AUTH's arguments.
var (
	errGeneric = errors.New("redis: the server answered with an error")
	errReply   = errors.New("redis: unexpected reply")
	errAuth    = errors.New("redis: authentication failed")
)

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

// SameServer reports whether two host:port endpoints may be one server: one
// usually listens on every loopback address, so those are told apart by port.
func SameServer(a, b string) bool {
	_, ap, _ := net.SplitHostPort(a)
	_, bp, _ := net.SplitHostPort(b)
	return a == b || Loopback(a) && Loopback(b) && ap == bp
}

// Loopback reports whether endpoint is a literal loopback address, which is all
// this package will dial.
func Loopback(endpoint string) bool {
	host, _, err := net.SplitHostPort(endpoint)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

// Occupied lists the databases in 1..15 that are not confirmed empty. A non-zero
// t.DB is selected first, and ErrRefused returned if the server cannot.
func Occupied(ctx context.Context, t Target) (map[int]bool, error) {
	c, err := open(ctx, t)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if t.DB != 0 {
		if err := c.ok("SELECT", strconv.Itoa(t.DB)); errors.Is(err, errGeneric) {
			return nil, ErrRefused
		} else if err != nil {
			return nil, err
		}
	}
	occupied := map[int]bool{}
	for db := 1; db <= 15; db++ {
		err := c.ok("SELECT", strconv.Itoa(db))
		if errors.Is(err, errGeneric) {
			// Indexes are contiguous from 0, so every higher one is refused too.
			for ; db <= 15; db++ {
				occupied[db] = true
			}
			break
		}
		if err != nil {
			return nil, err
		}
		size, err := c.command("DBSIZE")
		if err != nil {
			return nil, err
		}
		if size != ":0" {
			occupied[db] = true
		}
	}
	return occupied, nil
}

func run(ctx context.Context, t Target, then ...string) error {
	// Database 0 belongs to the main checkout.
	if t.DB < 1 || t.DB > 15 {
		return fmt.Errorf("refusing redis database %d outside 1..15", t.DB)
	}
	c, err := open(ctx, t)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.ok("SELECT", strconv.Itoa(t.DB)); err != nil {
		// "ERR" covers cluster mode and an index out of range; NOAUTH and LOADING say nothing about databases.
		if errors.Is(err, errGeneric) {
			return ErrRefused
		}
		return err
	}
	if len(then) == 0 {
		return nil
	}
	return c.ok(then...)
}

type client struct {
	net.Conn
	reply *bufio.Reader
}

// open dials and authenticates. One deadline covers everything sent on it.
func open(ctx context.Context, t Target) (*client, error) {
	if !Loopback(t.Endpoint) {
		return nil, fmt.Errorf("refusing redis server %s: not loopback", t.Endpoint)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.Endpoint)
	if err != nil {
		return nil, err
	}
	// The buffer bounds a reply line.
	c := &client{conn, bufio.NewReaderSize(conn, 512)}
	deadline, _ := ctx.Deadline()
	err = conn.SetDeadline(deadline)
	if err == nil && t.Password != "" {
		if t.Username != "" {
			err = c.ok("AUTH", t.Username, t.Password)
		} else {
			err = c.ok("AUTH", t.Password)
		}
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// command writes one command and returns a status or integer reply line.
func (c *client) command(args ...string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := io.WriteString(c, b.String()); err != nil {
		return "", err
	}
	line, err := c.reply.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errReply
	}
	if err != nil {
		return "", err
	}
	text, ok := strings.CutSuffix(string(line), "\r\n")
	switch {
	case ok && (strings.HasPrefix(text, "+") || strings.HasPrefix(text, ":")):
		return text, nil
	case strings.HasPrefix(text, "-NOAUTH "), strings.HasPrefix(text, "-WRONGPASS "):
		return "", errAuth
	case strings.HasPrefix(text, "-ERR "):
		return "", errGeneric
	}
	return "", errReply
}

// ok sends a command that only "+OK" answers.
func (c *client) ok(args ...string) error {
	text, err := c.command(args...)
	if err == nil && text != "+OK" {
		err = errReply
	}
	return err
}
