package guard

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

const (
	maxSessions = 32 // per silo
	sessionIdle = 2 * time.Hour
	sessionLife = 24 * time.Hour

	maxFails   = 10 // wrong passwords per address and silo
	failWindow = 5 * time.Minute
	maxFailers = 4096

	eventWindow = 10 * time.Minute
	maxEvents   = 30 // per silo and window
)

// sameSecret compares without telling how much was right, or how long it is.
func sameSecret(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

type session struct {
	slug          string
	pass          [32]byte // a changed password ends the session
	created, seen time.Time
}

type sessions struct {
	mu  sync.Mutex
	m   map[[32]byte]*session // by hash of the token
	now func() time.Time
}

func (s *sessions) dead(x *session) bool {
	n := s.now()
	return n.Sub(x.seen) > sessionIdle || n.Sub(x.created) > sessionLife
}

func (s *sessions) start(slug, pass string) string {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	tok := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	var oldest [32]byte
	var at time.Time
	count := 0
	for k, x := range s.m {
		if s.dead(x) {
			delete(s.m, k)
		} else if x.slug == slug {
			if count++; count == 1 || x.seen.Before(at) {
				oldest, at = k, x.seen
			}
		}
	}
	if count >= maxSessions {
		delete(s.m, oldest)
	}
	s.m[sha256.Sum256([]byte(tok))] = &session{slug: slug, pass: sha256.Sum256([]byte(pass)), created: s.now(), seen: s.now()}
	return tok
}

func (s *sessions) valid(tok, slug, pass string) bool {
	k, p := sha256.Sum256([]byte(tok)), sha256.Sum256([]byte(pass))
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.m[k]
	if x == nil || x.slug != slug {
		return false
	}
	if s.dead(x) || subtle.ConstantTimeCompare(x.pass[:], p[:]) != 1 {
		delete(s.m, k)
		return false
	}
	x.seen = s.now()
	return true
}

func (s *sessions) end(tok, slug string) {
	k := sha256.Sum256([]byte(tok))
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.m[k]; x != nil && x.slug == slug {
		delete(s.m, k)
	}
}

type counter struct {
	n     int
	since time.Time
}

// failures counts wrong passwords.
type failures struct {
	mu  sync.Mutex
	m   map[string]*counter
	now func() time.Time
}

// take reserves one try before the password is checked, so that many tries at
// the same moment cannot slip past the limit.
func (f *failures) take(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.now()
	c := f.m[key]
	if c != nil && n.Sub(c.since) > failWindow {
		delete(f.m, key)
		c = nil
	}
	if c == nil {
		if len(f.m) >= maxFailers {
			for k, x := range f.m {
				if n.Sub(x.since) > failWindow {
					delete(f.m, k)
				}
			}
			if len(f.m) >= maxFailers {
				return false
			}
		}
		c = &counter{since: n}
		f.m[key] = c
	}
	if c.n >= maxFails {
		return false
	}
	c.n++
	return true
}

func (f *failures) clear(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, key)
}

// eventLimit keeps a broken app from flooding the event list.
type eventLimit struct {
	mu  sync.Mutex
	m   map[string]*eventSeen
	now func() time.Time
}

type eventSeen struct {
	since time.Time
	texts map[string]bool
}

func (e *eventLimit) allow(slug, text string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	x := e.m[slug]
	if x == nil || e.now().Sub(x.since) > eventWindow {
		x = &eventSeen{since: e.now(), texts: map[string]bool{}}
		e.m[slug] = x
	}
	if x.texts[text] || len(x.texts) >= maxEvents {
		return false
	}
	x.texts[text] = true
	return true
}
