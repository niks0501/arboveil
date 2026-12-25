package cli

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"
)

// The two shapes the proxy serves: a worktree's host and one of its services.
// Some resolvers answer the first and not the second.
var localhostProbes = []string{"arboveil-probe.localhost", "web.arboveil-probe.arboveil.localhost"}

// probeLocalhost resolves both shapes and checks that every loopback family
// either of them gives leads to the proxy.
func probeLocalhost(ctx context.Context, lookup func(context.Context, string) ([]net.IPAddr, error), reach func(ip net.IP) error) error {
	reached := map[string]bool{}
	for _, name := range localhostProbes {
		ips, err := lookup(ctx, name)
		if err != nil || len(ips) == 0 {
			return fmt.Errorf("%s did not resolve", name)
		}
		for _, ip := range ips {
			if !ip.IP.IsLoopback() {
				return fmt.Errorf("%s resolves to %s, which is not loopback", name, ip.IP)
			}
			// The proxy binds exactly these two addresses.
			address := "::1"
			if ip.IP.To4() != nil {
				address = "127.0.0.1"
			}
			if reached[address] {
				continue
			}
			if err := reach(net.ParseIP(address)); err != nil {
				return fmt.Errorf("%s resolves to %s, but %w", name, address, err)
			}
			reached[address] = true
		}
	}
	return nil
}

// loopbackReach dials a running proxy on servingPort, or, with none running
// (servingPort 0), checks that one could listen on plannedPort.
func loopbackReach(servingPort, plannedPort int) func(net.IP) error {
	return func(ip net.IP) error {
		if servingPort != 0 {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(servingPort)), 300*time.Millisecond)
			if err != nil {
				return fmt.Errorf("the proxy does not answer there on port %d", servingPort)
			}
			return conn.Close()
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(plannedPort)))
		if err != nil {
			return fmt.Errorf("the proxy could not listen there: %w", err)
		}
		return ln.Close()
	}
}
