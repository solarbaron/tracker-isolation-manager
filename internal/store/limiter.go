package store

import (
	"net/netip"
	"sync"
	"time"
)

const (
	maxIPs      = 1024
	forgetAfter = time.Hour
)

// policy: the first `free` failures cost nothing, then each one doubles the wait.
type policy struct {
	free      int
	base, max time.Duration
}

var (
	ipPolicy = policy{free: 5, base: 30 * time.Second, max: 15 * time.Minute}
	// Softer, because a stranger can also use it to keep the owner out.
	globalPolicy = policy{free: 20, base: 10 * time.Second, max: 5 * time.Minute}
	// For people who are already logged in (change password, 2FA).
	accountPolicy = policy{free: 5, base: 30 * time.Second, max: 15 * time.Minute}
)

func (p policy) wait(n int) time.Duration {
	if n < p.free {
		return 0
	}
	d := p.base
	for range n - p.free {
		if d *= 2; d >= p.max {
			return p.max
		}
	}
	return d
}

type bucket struct {
	n    int
	last time.Time
	seq  uint64
}

func (b *bucket) blocked(p policy, now time.Time) bool {
	if now.Sub(b.last) > forgetAfter {
		b.n = 0
	}
	return now.Before(b.last.Add(p.wait(b.n)))
}

// ticket is an attempt that is already counted as a failure. Counting first
// means a burst of parallel guesses cannot slip through before the first one
// is known to be wrong.
type ticket struct {
	b    *bucket
	seq  uint64
	prev time.Time
}

func (b *bucket) take(now time.Time) ticket {
	t := ticket{b: b, prev: b.last}
	b.n++
	b.seq++
	b.last = now
	t.seq = b.seq
	return t
}

func (t ticket) giveBack() {
	if t.b.n > 0 {
		t.b.n--
	}
	if t.b.seq == t.seq { // nobody else tried in the meantime
		t.b.last = t.prev
	}
}

type limiter struct {
	mu     sync.Mutex
	global bucket
	ips    map[string]*bucket
}

type attempt struct {
	ip, global ticket
	key        string
}

// begin reports false when the caller must wait. Refused attempts are not
// counted, otherwise the owner could never get in again.
func (l *limiter) begin(ip string, now time.Time) (attempt, bool) {
	key := ipKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.global.blocked(globalPolicy, now) {
		return attempt{}, false
	}
	b := l.ips[key]
	if b != nil && b.blocked(ipPolicy, now) {
		return attempt{}, false
	}
	if b == nil {
		l.makeRoom(now)
		b = &bucket{}
		if l.ips == nil {
			l.ips = map[string]*bucket{}
		}
		l.ips[key] = b
	}
	return attempt{ip: b.take(now), global: l.global.take(now), key: key}, true
}

// cancel: the attempt was not a wrong guess. Earlier failures still count.
func (l *limiter) cancel(a attempt) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a.ip.giveBack()
	a.global.giveBack()
}

// success also forgives this address. The global count stays, so that the
// owner logging in does not help an attacker.
func (l *limiter) success(a attempt) {
	l.cancel(a)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ips[a.key] == a.ip.b {
		delete(l.ips, a.key)
	}
}

func (l *limiter) makeRoom(now time.Time) {
	if len(l.ips) < maxIPs {
		return
	}
	var oldest string
	var at time.Time
	for k, b := range l.ips {
		if now.Sub(b.last) > forgetAfter {
			delete(l.ips, k)
		} else if oldest == "" || b.last.Before(at) {
			oldest, at = k, b.last
		}
	}
	if len(l.ips) >= maxIPs {
		delete(l.ips, oldest)
	}
}

// ipKey treats an IPv6 /64 as one visitor, since one home gets that many
// addresses. Anything unreadable shares one bucket.
func ipKey(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return "unknown"
		}
		a = ap.Addr()
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// accountLimiter is the same idea with a single counter.
type accountLimiter struct {
	mu sync.Mutex
	b  bucket
}

func (l *accountLimiter) begin(now time.Time) (ticket, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b.blocked(accountPolicy, now) {
		return ticket{}, false
	}
	return l.b.take(now), true
}

func (l *accountLimiter) cancel(t ticket) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t.giveBack()
}

func (l *accountLimiter) success() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.n = 0
}
