package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate limits for login and register. Every attempt is counted before any
// password work, so a burst of concurrent requests cannot slip past the check;
// a successful login gives its attempts back. "IP" is the client address, an
// IPv6 address reduced to its /64 (one subscriber usually holds a whole /64).
const (
	limitWindow = 15 * time.Minute
	// loginPerUserIP: login attempts per (IP, username) and window.
	loginPerUserIP = 5
	// loginPerIP: login attempts per IP across all usernames and window.
	loginPerIP = 30
	// loginPerUser: login attempts per username across all addresses and
	// window, against guessing spread over many addresses. Requests with a
	// valid known-device cookie for that username skip this limit, so an
	// attacker can block an account only for new devices, not for the
	// devices its owner already logged in from.
	loginPerUser = 10
	// registerPerIP: register attempts per IP and window (each costs a hash).
	registerPerIP = 10
	// limiterMaxKeys bounds memory. When it is reached, expired entries go
	// first, then entries that are not blocking; an entry that is blocking is
	// never evicted (a new key is refused instead, failing closed).
	limiterMaxKeys = 100_000

	knownDeviceCookie = "known_device"
	knownDeviceTTL    = 30 * 24 * time.Hour
	knownDeviceLabel  = "known-device-v1"
)

type limitBucket struct {
	count int
	limit int       // count >= limit means the key is blocking
	reset time.Time // the fixed window ends here
}

// limiter keeps fixed-window counters in memory. Safe for concurrent use.
type limiter struct {
	now     func() time.Time
	maxKeys int

	mu      sync.Mutex
	buckets map[string]*limitBucket
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, maxKeys: limiterMaxKeys, buckets: map[string]*limitBucket{}}
}

// take counts one attempt for every key, all or nothing. It returns 0 when
// the attempt is allowed, else how long until the first full key frees up
// (and nothing is counted).
func (l *limiter) take(keys []string, limits []int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var wait time.Duration
	missing := 0
	for i, k := range keys {
		b := l.live(k, now)
		if b == nil {
			missing++
		} else if b.count >= limits[i] {
			wait = max(wait, b.reset.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	if missing > 0 && len(l.buckets)+missing > l.maxKeys {
		if wait := l.makeRoom(now, missing); wait > 0 {
			return wait
		}
	}
	for i, k := range keys {
		b := l.live(k, now)
		if b == nil {
			b = &limitBucket{reset: now.Add(limitWindow)}
			l.buckets[k] = b
		}
		b.limit = limits[i]
		b.count++
	}
	return 0
}

// makeRoom frees n slots: expired entries first, then entries that are not
// blocking. Blocking entries are never evicted; if there is still no room it
// returns how long until the first of them expires. l.mu is held.
func (l *limiter) makeRoom(now time.Time, n int) time.Duration {
	for k, b := range l.buckets {
		if !now.Before(b.reset) {
			delete(l.buckets, k)
		}
	}
	for k, b := range l.buckets {
		if len(l.buckets)+n <= l.maxKeys {
			break
		}
		if b.count < b.limit {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets)+n <= l.maxKeys {
		return 0
	}
	soonest := limitWindow
	for _, b := range l.buckets {
		soonest = min(soonest, b.reset.Sub(now))
	}
	return max(soonest, time.Second)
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

// loginKeys returns the limiter keys and limits of a login attempt: per
// (IP, username), per IP, and per username unless the request comes from a
// known device of that username.
func loginKeys(ip, username string, knownDevice bool) ([]string, []int) {
	keys := []string{"login\x00" + ip + "\x00" + username, "login-ip\x00" + ip}
	limits := []int{loginPerUserIP, loginPerIP}
	if !knownDevice {
		keys = append(keys, "login-user\x00"+username)
		limits = append(limits, loginPerUser)
	}
	return keys, limits
}

// Minimum prefix lengths for TRUSTED_PROXIES (#86, #133). A wider entry, or
// several that add up to the whole space, such as 0.0.0.0/1,128.0.0.0/1,
// would let any client name its own rate-limit key in X-Forwarded-For. IPv4
// stops at /8 (10.0.0.0/8); IPv6 at /16, except the private ranges below.
const (
	minTrustedProxyBits4 = 8
	minTrustedProxyBits6 = 16
)

// privateIPv6Ranges are IPv6 entries accepted although wider than /16: the
// unique local addresses (fc00::/7 and its used half fd00::/8), which a
// cluster network may hand out whole.
var privateIPv6Ranges = []netip.Prefix{
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fd00::/8"),
}

// ipv4MappedRange holds the IPv4-mapped addresses (::ffff:0:0/96).
var ipv4MappedRange = netip.MustParsePrefix("::ffff:0:0/96")

// parseTrustedProxies reads TRUSTED_PROXIES: comma-separated CIDRs. An
// IPv4-mapped prefix (::ffff:10.42.0.0/112) is stored unmapped
// (10.42.0.0/16), because clientIP unmaps the peer before matching.
func parseTrustedProxies(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(v, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		p, err := parseTrustedProxy(part)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES: %w", err)
		}
		out = append(out, p)
	}
	return out, nil
}

func parseTrustedProxy(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	p = p.Masked()
	if p.Addr().Is6() && p.Bits() < 96 && p.Overlaps(ipv4MappedRange) {
		// clientIP unmaps the peer, so such an entry would never match (#134).
		return netip.Prefix{}, fmt.Errorf("%s covers IPv4-mapped addresses with a prefix shorter than /96, which never matches; write the IPv4 network itself, such as 10.42.0.0/16", s)
	}
	if p.Addr().Is4In6() {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	minBits := minTrustedProxyBits4
	if p.Addr().Is6() {
		if slices.Contains(privateIPv6Ranges, p) {
			return p, nil
		}
		minBits = minTrustedProxyBits6
	}
	if p.Bits() < minBits {
		return netip.Prefix{}, fmt.Errorf("%s is wider than /%d and would trust far too many addresses; list only your proxies' networks", s, minBits)
	}
	return p, nil
}

// clientIP is the client address used for rate limits: an IPv4 address as is,
// an IPv6 address as its /64 prefix.
//
// X-Forwarded-For counts only when the peer is in trusted. Every proxy appends
// the address it saw, so the list is read from the right, past our own
// proxies; the first other address is the client. Entries further left are
// whatever the caller sent and are never reached.
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap().WithZone("")
	isProxy := func(a netip.Addr) bool {
		return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(a) })
	}
	if isProxy(addr) {
		addr = forwardedClient(r.Header.Values("X-Forwarded-For"), addr, isProxy)
	}
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return host
	}
	return prefix.String()
}

// maxForwardedHops bounds how many X-Forwarded-For entries are read. Our
// chain is the load balancer and the ingress; anything deeper is the caller's.
const maxForwardedHops = 8

// forwardedClient walks the X-Forwarded-For lines from the right, starting at
// the peer addr, while the current address is one of our proxies. It slices
// the lines in place, so its cost does not grow with the header's size.
func forwardedClient(lines []string, addr netip.Addr, isProxy func(netip.Addr) bool) netip.Addr {
	hops := 0
	for li := len(lines) - 1; li >= 0; li-- {
		rest := lines[li]
		for {
			if !isProxy(addr) || hops == maxForwardedHops {
				return addr
			}
			i := strings.LastIndexByte(rest, ',')
			hop, err := netip.ParseAddr(strings.TrimSpace(rest[i+1:]))
			if err != nil {
				return addr // not written by a proxy of ours: keep the last known hop
			}
			addr = hop.Unmap().WithZone("")
			hops++
			if i < 0 {
				break
			}
			rest = rest[:i]
		}
	}
	return addr
}

// tooMany writes 429 with Retry-After in whole seconds (at least 1).
func tooMany(w http.ResponseWriter, wait time.Duration) {
	secs := int((wait + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
}

// knownDeviceKey derives the cookie signing key from JWT_SECRET, so the raw
// secret is never used for two purposes.
func (s *Server) knownDeviceKey() []byte {
	m := hmac.New(sha256.New, s.JWTSecret)
	m.Write([]byte(knownDeviceLabel))
	return m.Sum(nil)
}

func (s *Server) signKnownDevice(payload string) []byte {
	m := hmac.New(sha256.New, s.knownDeviceKey())
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// knownDeviceValue is "<base64 username|issued>.<base64 HMAC>".
func (s *Server) knownDeviceValue(username string) string {
	payload := username + "|" + strconv.FormatInt(s.Now().Unix(), 10)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(s.signKnownDevice(payload))
}

// isKnownDevice reports whether r carries a genuine, unexpired known-device
// cookie issued to username (set at a successful login or register).
func (s *Server) isKnownDevice(r *http.Request, username string) bool {
	c, err := r.Cookie(knownDeviceCookie)
	if err != nil {
		return false
	}
	p, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || !hmac.Equal(got, s.signKnownDevice(string(payload))) {
		return false
	}
	name, ts, ok := strings.Cut(string(payload), "|")
	if !ok || name != username {
		return false
	}
	issued, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	now := s.Now()
	t := time.Unix(issued, 0)
	return !t.After(now) && now.Before(t.Add(knownDeviceTTL))
}

func (s *Server) setKnownDeviceCookie(w http.ResponseWriter, username string) {
	// nosemgrep: cookie-missing-secure -- Secure is CookieSecure, off only when APP_ENV=development
	http.SetCookie(w, &http.Cookie{
		Name: knownDeviceCookie, Value: s.knownDeviceValue(username), Path: "/api/login",
		MaxAge: int(knownDeviceTTL / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.CookieSecure,
	})
}
