package egress

import (
	"context"
	"fmt"
	"net"
	"time"

	"tim/internal/gate"
	"tim/internal/netname"
)

// LookupCoreAddr finds our own address on tim-core through its alias, which
// exists on that network only. Listening there and nowhere else keeps the port
// away from the silos' networks and from the published one. It keeps trying for
// 30 seconds and fails unless there is exactly one address.
func LookupCoreAddr(alias string) (string, error) {
	return lookupCore(net.DefaultResolver.LookupHost, alias, 30*time.Second, time.Second)
}

func lookupCore(lookup func(context.Context, string) ([]string, error), alias string, total, wait time.Duration) (string, error) {
	if alias == "" {
		return "", fmt.Errorf("no tim-core alias is set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), total)
	defer cancel()
	var last error
	for {
		as, err := lookup(ctx, netname.Full(alias))
		switch {
		case err != nil:
			// Running out of time must not hide the real reason.
			if last == nil || ctx.Err() == nil {
				last = err
			}
		case len(as) != 1:
			last = fmt.Errorf("found %d addresses, need exactly one", len(as))
		default:
			ip := net.ParseIP(as[0])
			if ip != nil && !ip.IsUnspecified() && !gate.IsPublic(ip) {
				return as[0], nil
			}
			last = fmt.Errorf("%s is not a private address", as[0])
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("looking up %s: %w", alias, last)
		case <-time.After(wait):
		}
	}
}
