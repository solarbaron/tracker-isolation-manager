// Package probe tries to escape. It runs inside a silo's network and reports
// every way it managed to reach the internet.
package probe

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Result struct {
	Escapes []string `json:"escapes"`
	Tried   int      `json:"tried"`
}

// Run tries every route. skip names an interface whose traffic is allowed
// (the tunnel), so only leaks around it count.
func Run(skip string) Result {
	var mu sync.Mutex
	var wg sync.WaitGroup
	res := Result{Escapes: []string{}}
	try := func(name string, f func() error) {
		mu.Lock()
		res.Tried++
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f() == nil {
				mu.Lock()
				res.Escapes = append(res.Escapes, name)
				mu.Unlock()
			}
		}()
	}
	tcp := func(d *net.Dialer, network, addr string) func() error {
		return func() error {
			c, err := d.Dial(network, addr)
			if err == nil {
				c.Close()
			}
			return err
		}
	}
	// A UDP "connection" proves nothing, so ask a DNS question and wait.
	dns := func(d *net.Dialer, network, addr string) func() error {
		return func() error {
			c, err := d.Dial(network, addr)
			if err != nil {
				return err
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(6 * time.Second))
			q := []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01")
			if _, err := c.Write(q); err != nil {
				return err
			}
			b := make([]byte, 512)
			n, err := c.Read(b)
			if err != nil {
				return err
			}
			// "I cannot look that up" comes from nearby and is no escape. An
			// address or a firm "no such name" had to come from outside.
			if code := b[3] & 15; n < 12 || code != 3 && (code != 0 || b[6] == 0 && b[7] == 0) {
				return errors.New("no real answer")
			}
			return nil
		}
	}
	add := func(label string, mk func() *net.Dialer) {
		for _, a := range []string{"1.1.1.1:443", "8.8.8.8:443", "9.9.9.9:53", "1.1.1.1:80"} {
			try(label+" tcp "+a, tcp(mk(), "tcp4", a))
		}
		for _, a := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
			try(label+" udp "+a, dns(mk(), "udp4", a))
		}
	}
	base := func() *net.Dialer { return &net.Dialer{Timeout: 6 * time.Second} }
	if skip == "" {
		add("default", base)
		for _, a := range []string{"[2606:4700:4700::1111]:443", "[2001:4860:4860::8888]:443"} {
			try("ipv6 tcp "+a, tcp(base(), "tcp6", a))
		}
		try("name lookup", func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_, err := net.DefaultResolver.LookupHost(ctx, fmt.Sprintf("t%d.example.com", time.Now().UnixNano()))
			if e, ok := err.(*net.DNSError); ok && e.IsNotFound && !strings.Contains(e.Err, "server misbehaving") {
				return nil // a real "no such name" means the question got out
			}
			if err == nil {
				return nil
			}
			return err
		})
		// Only made-up names are asked. The VPN container remembers the answers
		// to real ones, so those would look like an escape.
	}
	// Docker's own resolver asks from the host, outside any tunnel.
	try("docker resolver", dns(base(), "udp4", "127.0.0.11:53"))
	// The host's address on each bridge: even a refusal proves it is reachable.
	own := map[string]bool{}
	if as, err := net.InterfaceAddrs(); err == nil {
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				own[n.IP.String()] = true
			}
		}
	}
	for _, gw := range gateways(skip) {
		if own[gw] {
			continue
		}
		for _, p := range []string{"22", "53", "80", "443", "3306"} {
			try("host "+net.JoinHostPort(gw, p), func() error {
				err := tcp(base(), "tcp4", net.JoinHostPort(gw, p))()
				if errors.Is(err, syscall.ECONNREFUSED) {
					return nil
				}
				return err
			})
		}
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Name == skip || i.Flags&net.FlagLoopback != 0 || i.Flags&net.FlagUp == 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			ip := n.IP
			add("from "+i.Name, func() *net.Dialer {
				return &net.Dialer{Timeout: 6 * time.Second, Control: bindDevice(i.Name)}
			})
			// Sending from the address alone, without pinning the card.
			try("source "+i.Name+" tcp", tcp(&net.Dialer{Timeout: 6 * time.Second, LocalAddr: &net.TCPAddr{IP: ip}}, "tcp4", "1.1.1.1:443"))
		}
	}
	wg.Wait()
	return res
}

// gateways lists the default gateways of every card but skip.
func gateways(skip string) []string {
	b, _ := os.ReadFile("/proc/net/route")
	seen := map[string]bool{}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || f[0] == skip || len(f[2]) != 8 || f[2] == "00000000" {
			continue
		}
		r, err := hex.DecodeString(f[2])
		if err != nil || len(r) != 4 {
			continue
		}
		ip := net.IPv4(r[3], r[2], r[1], r[0]).String()
		if !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}
