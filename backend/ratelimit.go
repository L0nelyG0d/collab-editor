package main

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Rate limits for login and register. Every attempt is counted before any
// password work, so a burst of concurrent requests cannot slip past the check;
// a successful login gives its attempts back.
const (
	limitWindow = 15 * time.Minute
	// loginPerUserIP: login attempts per (IP, username) and window.
	loginPerUserIP = 5
	// loginPerIP: login attempts per IP across all usernames and window.
	loginPerIP = 30
	// registerPerIP: register attempts per IP and window (each costs a hash).
	registerPerIP = 10
	// limiterMaxKeys bounds memory; expired keys are swept when it is reached.
	limiterMaxKeys = 10_000
)

type limitBucket struct {
	count int
	reset time.Time // the fixed window ends here
}

// limiter keeps fixed-window counters in memory. Safe for concurrent use.
type limiter struct {
	now func() time.Time

	mu      sync.Mutex
	buckets map[string]*limitBucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, buckets: map[string]*limitBucket{}}
}

// take counts one attempt for every key, all or nothing. It returns 0 when
// the attempt is allowed, else how long until the first full key frees up
// (and nothing is counted).
func (l *limiter) take(keys []string, limits []int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var wait time.Duration
	for i, k := range keys {
		if b := l.live(k, now); b != nil && b.count >= limits[i] {
			wait = max(wait, b.reset.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	for _, k := range keys {
		b := l.live(k, now)
		if b == nil {
			if len(l.buckets) >= limiterMaxKeys {
				l.sweep(now)
			}
			b = &limitBucket{reset: now.Add(limitWindow)}
			l.buckets[k] = b
		}
		b.count++
	}
	return 0
}

// giveBack returns one counted attempt for each key.
func (l *limiter) giveBack(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		if b := l.buckets[k]; b != nil {
			if b.count--; b.count <= 0 {
				delete(l.buckets, k)
			}
		}
	}
}

// forget drops the counters of the given keys.
func (l *limiter) forget(keys ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		delete(l.buckets, k)
	}
}

// live returns the bucket for k unless its window is over. l.mu is held.
func (l *limiter) live(k string, now time.Time) *limitBucket {
	b := l.buckets[k]
	if b != nil && !now.Before(b.reset) {
		delete(l.buckets, k)
		return nil
	}
	return b
}

// sweep drops expired buckets and, if still full, arbitrary ones. l.mu is held.
func (l *limiter) sweep(now time.Time) {
	for k, b := range l.buckets {
		if !now.Before(b.reset) {
			delete(l.buckets, k)
		}
	}
	for k := range l.buckets {
		if len(l.buckets) < limiterMaxKeys {
			break
		}
		delete(l.buckets, k)
	}
}

func loginKeys(ip, username string) []string {
	return []string{"login\x00" + ip + "\x00" + username, "login-ip\x00" + ip}
}

var loginLimits = []int{loginPerUserIP, loginPerIP}

// clientIP is the host part of RemoteAddr. Forwarding headers are ignored on
// purpose: a client could pick a fresh value for every request.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// tooMany writes 429 with Retry-After in whole seconds (at least 1).
func tooMany(w http.ResponseWriter, wait time.Duration) {
	secs := int((wait + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
}
