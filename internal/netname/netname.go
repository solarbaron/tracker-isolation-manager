// Package netname dials containers by name.
package netname

import (
	"context"
	"net"
	"strings"
)

// Full ends a plain container name with a dot. Without it a resolver that does
// not know the name asks again with the home network's search domain added, and
// another machine may answer. Addresses and names with dots stay as they are.
func Full(host string) string {
	if host == "" || strings.ContainsAny(host, ".:") || net.ParseIP(host) != nil {
		return host
	}
	return host + "."
}

// Dial is d.DialContext with Full applied to the host.
func Dial(d *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, p, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		return d.DialContext(ctx, network, net.JoinHostPort(Full(h), p))
	}
}
