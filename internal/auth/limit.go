package auth

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Limiter counts events in a sliding window, in memory (a restart forgets
// them, which is fine for this use). It is per client IP, or one global
// counter.
type Limiter struct {
	max    int
	window time.Duration
	byIP   bool
	now    func() time.Time

	mu   sync.Mutex
	hits map[string][]time.Time
}

// NewLimiter allows max events per window.
func NewLimiter(max int, window time.Duration, byIP bool) *Limiter {
	return &Limiter{max: max, window: window, byIP: byIP, now: time.Now, hits: map[string][]time.Time{}}
}

func (l *Limiter) key(r *http.Request) string {
	if l.byIP {
		return ClientIP(r)
	}
	return ""
}

// recent drops old hits of a key and returns the rest. Call with mu held.
func (l *Limiter) recent(key string) []time.Time {
	cutoff := l.now().Add(-l.window)
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(l.hits, key)
	}
	return h
}

// Over reports whether the client already used up its allowance.
func (l *Limiter) Over(r *http.Request) bool { return l.OverKey(l.key(r)) }

// Hit records one event.
func (l *Limiter) Hit(r *http.Request) { l.HitKey(l.key(r)) }

// OverKey is Over for a limiter that counts by a key of the caller's choice,
// such as a username.
func (l *Limiter) OverKey(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key)) >= l.max
}

// HitKey is Hit for a key of the caller's choice.
func (l *Limiter) HitKey(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.recent(key)
	if len(h) < l.max { // more would not change the answer
		l.hits[key] = append(h, l.now())
	}
	if len(l.hits) > 10000 { // many different IPs: sweep the stale ones
		for k := range l.hits {
			l.recent(k)
		}
	}
}

// ClientIP is the address of the client as our reverse proxy saw it. The web
// port listens on loopback only, and Caddy sets X-Real-IP for every request,
// replacing anything the client sent. Nobody else can reach the port, so the
// header can be trusted. Without it (direct access in tests) the connection's
// own address is used.
func ClientIP(r *http.Request) string {
	if ip, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
		return ip.String()
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
