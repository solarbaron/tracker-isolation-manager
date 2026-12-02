package egress

import (
	"sync"
	"time"
)

const (
	maxTries  = 10
	lockFor   = 5 * time.Minute
	maxLogins = 1000

	eventEvery = time.Hour
	maxKeys    = 500
	moreKey    = "more"
)

var now = time.Now

type loginResult int

const (
	loginBad loginResult = iota
	loginOK
	loginLocked
)

// limiter counts wrong passwords.
type limiter struct {
	mu sync.Mutex
	m  map[string]*tries
}

type tries struct {
	n     int
	until time.Time
}

// try holds the lock during check, so guessing in parallel gains nothing.
func (l *limiter) try(key string, check func() bool) loginResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := now()
	e := l.m[key]
	if e != nil && t.After(e.until) {
		delete(l.m, key)
		e = nil
	}
	if e != nil && e.n >= maxTries {
		return loginLocked
	}
	if check() {
		delete(l.m, key)
		return loginOK
	}
	if e == nil {
		if l.m == nil {
			l.m = map[string]*tries{}
		}
		if len(l.m) >= maxLogins {
			for k, v := range l.m {
				if t.After(v.until) {
					delete(l.m, k)
				}
			}
			if len(l.m) >= maxLogins {
				return loginBad
			}
		}
		e = &tries{}
		l.m[key] = e
	}
	e.n++
	e.until = t.Add(lockFor)
	if e.n >= maxTries {
		return loginLocked
	}
	return loginBad
}

type onceResult int

const (
	fresh onceResult = iota
	seen
	full
)

// throttle remembers what was reported in the last hour.
type throttle struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (t *throttle) first(key string) onceResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := now()
	if at, ok := t.m[key]; ok && n.Sub(at) < eventEvery {
		return seen
	}
	if t.m == nil {
		t.m = map[string]time.Time{}
	}
	if len(t.m) >= maxKeys {
		for k, at := range t.m {
			if n.Sub(at) >= eventEvery {
				delete(t.m, k)
			}
		}
		if len(t.m) >= maxKeys && key != moreKey {
			return full
		}
	}
	t.m[key] = n
	return fresh
}

func (t *throttle) forget(key string) {
	t.mu.Lock()
	delete(t.m, key)
	t.mu.Unlock()
}
