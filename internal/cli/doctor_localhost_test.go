package cli

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// ARBO-161 part 6: doctor catches a resolver that answers only the worktree
// host shape, and a loopback family on which the proxy does not answer.
func TestProbeLocalhost(t *testing.T) {
	const short, long = "arboveil-probe.localhost", "web.arboveil-probe.arboveil.localhost"
	both := []string{"::1", "127.0.0.1"}
	for _, tc := range []struct {
		name    string
		answers map[string][]string
		deaf    string
		want    string
	}{
		{"both shapes and families", map[string][]string{short: both, long: both}, "", ""},
		{"IPv4 only", map[string][]string{short: {"127.0.0.1"}, long: {"127.0.0.1"}}, "::1", ""},
		{"service shape unresolved", map[string][]string{short: both}, "", long + " did not resolve"},
		{"service shape leaves the machine", map[string][]string{short: both, long: {"192.0.2.7"}}, "", "not loopback"},
		{"nothing on IPv6", map[string][]string{short: {"127.0.0.1"}, long: both}, "::1", long + " resolves to ::1, but"},
	} {
		lookup := func(_ context.Context, name string) (out []net.IPAddr, err error) {
			for _, a := range tc.answers[name] {
				out = append(out, net.IPAddr{IP: net.ParseIP(a)})
			}
			return out, nil
		}
		err := probeLocalhost(t.Context(), lookup, func(ip net.IP) error {
			if ip.String() == tc.deaf {
				return errors.New("no answer")
			}
			return nil
		})
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// ARBO-161 part 6: with a proxy running, a family it does not listen on fails.
func TestLoopbackReachDialsTheRunningProxy(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	reach := loopbackReach(ln.Addr().(*net.TCPAddr).Port, 0)
	if err := reach(net.ParseIP("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if err := reach(net.ParseIP("::1")); err == nil {
		t.Fatal("an address nothing listens on passed")
	}
}
