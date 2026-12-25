package sink

import (
	"net"
	"net/textproto"
	"testing"
)

// Intent (the v0.3 plan's AUTH PLAIN fix): a client that sends AUTH PLAIN
// without credentials is challenged for them first, per RFC 4954.
func TestAuthPlainChallengesForCredentials(t *testing.T) {
	m := NewManager(nil)
	defer m.Close()
	port, err := m.EnsureSMTP("wt")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTCP("tcp", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	c := textproto.NewConn(conn)
	defer c.Close()
	say := func(line string, want int) {
		t.Helper()
		if line != "" {
			if err := c.PrintfLine("%s", line); err != nil {
				t.Fatal(err)
			}
		}
		if _, msg, err := c.ReadResponse(want); err != nil {
			t.Fatalf("%q: %v %s", line, err, msg)
		}
	}
	say("", 220)
	say("AUTH PLAIN", 334)
	say("AHVzZXIAcGFzcw==", 235)
	say("AUTH PLAIN AHVzZXIAcGFzcw==", 235)
	say("AUTH PLAIN", 334)
	say("*", 501)
	// The credentials line was consumed, not answered as a command of its own.
	say("QUIT", 221)
}
