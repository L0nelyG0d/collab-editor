package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Rate limits for login and register. Every attempt is counted before any
// password work, so a burst of concurrent requests cannot slip past the check;
// a successful login gives its attempts back. "IP" is the client address, an
// IPv6 address reduced to its /64 (one subscriber usually holds a whole /64).
//
// The counters live in the rate_limits table (#183), so every pod behind the
// load balancer counts against the same limits. When the database cannot be
// reached the attempt is refused with 503 before any password work: the
// limiter fails closed, never open.
//
// The constants are the defaults; the RATE_LIMIT_WINDOW, LOGIN_LIMIT_* and
// REGISTER_LIMIT_PER_IP variables override them (rateLimitsFromEnv).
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

	// limiterTimeout bounds one limiter statement; a database that does not
	// answer in time counts as unreachable (503).
	limiterTimeout = 5 * time.Second

	knownDeviceCookie = "known_device"
	knownDeviceTTL    = 30 * 24 * time.Hour
	knownDeviceLabel  = "known-device-v1"
)

// rateLimits are the login and register limits: attempts per key and window.
type rateLimits struct {
	Window         time.Duration // RATE_LIMIT_WINDOW
	LoginPerUserIP int           // LOGIN_LIMIT_PER_USER_IP
	LoginPerIP     int           // LOGIN_LIMIT_PER_IP
	LoginPerUser   int           // LOGIN_LIMIT_PER_USER
	RegisterPerIP  int           // REGISTER_LIMIT_PER_IP
}

var defaultRateLimits = rateLimits{
	Window: limitWindow, LoginPerUserIP: loginPerUserIP, LoginPerIP: loginPerIP,
	LoginPerUser: loginPerUser, RegisterPerIP: registerPerIP,
}

// Bounds of the limit variables. A window over a day would keep a blocked
// key for longer than anyone waits; the upper count is far above any real
// use and only stops typos such as an extra zero run.
const (
	maxRateLimit       = 1_000_000
	minRateLimitWindow = time.Second
	maxRateLimitWindow = 24 * time.Hour
)

// rateLimitsFromEnv overrides defaultRateLimits with the variables that are
// set. Every error names its variable; an invalid value stops the start.
func rateLimitsFromEnv(getenv func(string) string) (rateLimits, error) {
	l := defaultRateLimits
	for _, c := range []struct {
		name string
		dst  *int
	}{
		{"LOGIN_LIMIT_PER_USER_IP", &l.LoginPerUserIP},
		{"LOGIN_LIMIT_PER_IP", &l.LoginPerIP},
		{"LOGIN_LIMIT_PER_USER", &l.LoginPerUser},
		{"REGISTER_LIMIT_PER_IP", &l.RegisterPerIP},
	} {
		v := getenv(c.name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxRateLimit {
			return l, fmt.Errorf("%s must be a whole number from 1 to %d", c.name, maxRateLimit)
		}
		*c.dst = n
	}
	if v := getenv("RATE_LIMIT_WINDOW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < minRateLimitWindow || d > maxRateLimitWindow {
			return l, fmt.Errorf("RATE_LIMIT_WINDOW must be a duration from %s to %s, such as 15m", minRateLimitWindow, maxRateLimitWindow)
		}
		l.Window = d
	}
	return l, nil
}

// limiter keeps fixed-window counters in the rate_limits table, one row per
// key: count, the limit it was last checked against, and the end of its
// window. Rows whose window is over are reused by the next attempt and
// deleted by the hourly purge (purgeExpired, run by the purge_trash job).
type limiter struct {
	db     *pgxpool.Pool
	window func() time.Duration
	// prefix is put before every key. Empty in production; tests give each
	// Server its own, so servers on the shared test database do not count
	// against each other unless a test makes them.
	prefix string
}

// newLimiterPrefix returns the key prefix of a new Server (tests replace it).
var newLimiterPrefix = func() string { return "" }

func newLimiter(db *pgxpool.Pool, window func() time.Duration) *limiter {
	return &limiter{db: db, window: window, prefix: newLimiterPrefix()}
}

// Cap new keys at 256 live rows per bucket, or 65,536 per database. Full
// buckets still service existing keys. Only live rows count: an expired row
// no longer holds a slot, so rows that wait for the hourly purge cannot keep
// a bucket full (#222 red-team). Expired rows are bounded by the purge: at
// most the keys of the windows that ended since the last purge.
const rateLimitBucketRows = 256

// Lock only affected buckets and always in bucket order. The two-integer
// advisory lock namespace is separate from the job and schema locks. The
// following statement must take a fresh READ COMMITTED snapshot after waiting.
const lockRateLimitBucketsSQL = `SELECT pg_advisory_xact_lock(222, bucket)
FROM (SELECT DISTINCT hashtext(k) & 255 AS bucket FROM unnest($1::text[]) AS keys(k)
      ORDER BY bucket) AS buckets`

// takeSQL makes one admission decision for all requested keys. It avoids
// even attempting inserts or updates when any key blocks or any new slot
// would exceed capacity. The bucket index bounds the cost of counting slots.
const takeSQL = `WITH requested AS MATERIALIZED (
	SELECT key, lim FROM unnest($1::text[], $2::int[]) AS k(key, lim)
), blocked AS (
	SELECT max(r.reset_at) AS reset_at
	FROM requested k JOIN rate_limits r USING (key)
	WHERE r.reset_at > statement_timestamp() AND r.count >= k.lim
), missing AS (
	SELECT hashtext(k.key) & 255 AS bucket, count(*) AS slots
	FROM requested k
	WHERE (SELECT reset_at FROM blocked) IS NULL
	  AND NOT EXISTS (SELECT 1 FROM rate_limits r WHERE r.key = k.key)
	GROUP BY 1
), at_capacity AS (
	SELECT 1 FROM missing m
	WHERE m.slots + (SELECT count(*) FROM rate_limits r
	                 WHERE (hashtext(r.key) & 255) = m.bucket AND r.reset_at > statement_timestamp()) > $4
), counted AS (
	INSERT INTO rate_limits AS r (key, count, "limit", reset_at)
	SELECT k.key, 1, k.lim, statement_timestamp() + make_interval(secs => $3)
	FROM requested k
	WHERE (SELECT reset_at FROM blocked) IS NULL AND NOT EXISTS (SELECT 1 FROM at_capacity)
	ORDER BY k.key
	ON CONFLICT (key) DO UPDATE SET
		count = CASE WHEN r.reset_at > statement_timestamp() THEN r.count + 1 ELSE 1 END,
		"limit" = excluded."limit",
		reset_at = CASE WHEN r.reset_at > statement_timestamp() THEN r.reset_at ELSE excluded.reset_at END
	WHERE r.reset_at <= statement_timestamp() OR r.count < excluded."limit"
	RETURNING 1
)
SELECT COALESCE(EXTRACT(EPOCH FROM reset_at - statement_timestamp())::double precision,
	CASE WHEN EXISTS (SELECT 1 FROM at_capacity) THEN LEAST($3, 60) ELSE 0 END),
	(SELECT count(*) FROM counted)
FROM blocked`

// settleSQL gives one attempt back for keys in $1 and drops keys in $2.
// It only decreases counts or deletes rows. Sort the locks like takeSQL.
const settleSQL = `WITH locked AS (
	SELECT key, count FROM rate_limits WHERE key = ANY($1::text[]) OR key = ANY($2::text[])
	ORDER BY key FOR UPDATE
), dropped AS (
	DELETE FROM rate_limits r USING locked l
	WHERE r.key = l.key AND (l.key = ANY($2::text[]) OR l.count <= 1)
)
UPDATE rate_limits r SET count = r.count - 1 FROM locked l
WHERE r.key = l.key AND NOT l.key = ANY($2::text[]) AND l.count > 1`

// take counts one attempt for every key, all or nothing. A positive wait
// means the request was refused. An error fails closed at the caller.
func (l *limiter) take(ctx context.Context, keys []string, limits []int) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, limiterTimeout)
	defer cancel()

	full := l.keys(keys)
	var seconds float64
	err := pgx.BeginTxFunc(ctx, l.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockRateLimitBucketsSQL, full); err != nil {
			return err
		}
		var counted int
		if err := tx.QueryRow(ctx, takeSQL, full, limits, l.window().Seconds(), rateLimitBucketRows).Scan(&seconds, &counted); err != nil {
			return err
		}
		// During a rolling update an older pod may write without taking
		// bucket locks. Fail closed and roll back any partial admission.
		if seconds == 0 && counted != len(full) {
			return fmt.Errorf("rate limiter counted %d of %d keys", counted, len(full))
		}
		return nil
	})
	if err != nil || seconds == 0 {
		return 0, err
	}
	return max(time.Duration(seconds*float64(time.Second)), time.Second), nil
}

// giveBack returns one counted attempt for each key.
func (l *limiter) giveBack(ctx context.Context, keys ...string) error {
	return l.settle(ctx, keys, nil)
}

// settle gives one attempt back for each key in back and forgets the keys in
// drop, in one statement.
func (l *limiter) settle(ctx context.Context, back, drop []string) error {
	ctx, cancel := context.WithTimeout(ctx, limiterTimeout)
	defer cancel()
	_, err := l.db.Exec(ctx, settleSQL, l.keys(back), l.keys(drop))
	return err
}

// keys returns keys with the limiter's prefix.
func (l *limiter) keys(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = l.prefix + k
	}
	return out
}

// Limiter keys: a kind, then the client address and the username, joined by
// "|", which neither an address nor a valid username contains. (PostgreSQL
// text cannot hold the NUL byte the in-memory keys used.)
func registerKey(ip string) string { return "register|" + ip }

// loginKeys returns the limiter keys and limits of a login attempt: per
// (IP, username), per IP, and per username unless the request comes from a
// known device of that username.
func (rl rateLimits) loginKeys(ip, username string, knownDevice bool) ([]string, []int) {
	keys := []string{"login|" + ip + "|" + username, "login-ip|" + ip}
	limits := []int{rl.LoginPerUserIP, rl.LoginPerIP}
	if !knownDevice {
		keys = append(keys, "login-user|"+username)
		limits = append(limits, rl.LoginPerUser)
	}
	return keys, limits
}

// limiterDown answers 503 when the limiter could not reach the database: the
// attempt is refused, never let through unchecked.
func limiterDown(w http.ResponseWriter, r *http.Request, err error) {
	requestLogger(r.Context()).Error("rate limiter: database unavailable, attempt refused", slog.Any("error", err))
	writeError(w, http.StatusServiceUnavailable, "service unavailable, try again later")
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
	// nosemgrep: cookie-missing-secure -- Secure is CookieSecure: COOKIE_SECURE, or unless APP_ENV=development when unset
	http.SetCookie(w, &http.Cookie{
		Name: knownDeviceCookie, Value: s.knownDeviceValue(username), Path: "/api/login",
		MaxAge: int(knownDeviceTTL / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.CookieSecure,
	})
}
