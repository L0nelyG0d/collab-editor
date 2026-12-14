package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestClientIP(t *testing.T) {
	t.Parallel()
	tests := []struct{ remote, want string }{
		{"192.0.2.7:1234", "192.0.2.7"},
		{"[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2::1]:443", "2001:db8:1:2::/64"},
		{"[2001:db8:1:3::1]:443", "2001:db8:1:3::/64"},
		{"[::ffff:192.0.2.7]:80", "192.0.2.7"},
		{"[::1]:80", "::/64"},
		{"not-an-address", "not-an-address"},
	}
	for _, tt := range tests {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tt.remote
		if got := clientIP(r, nil); got != tt.want {
			t.Errorf("clientIP(%q) = %q, want %q", tt.remote, got, tt.want)
		}
	}
}

// takeAttempt calls l.take and fails the test on a database error.
func takeAttempt(t *testing.T, l *limiter, keys []string, limits []int) time.Duration {
	t.Helper()
	w, err := l.take(t.Context(), keys, limits)
	if err != nil {
		t.Fatalf("take %v: %v", keys, err)
	}
	return w
}

// The counters live in the database now (#183): there is no key cap and no
// eviction, so a blocking entry stays blocking however many other keys are
// counted, and an expired entry starts a new window.
func TestLimiterEvictionKeepsBlockingEntries(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	l := env.srv.limiter
	for _, k := range []string{"A", "B", "C"} {
		if w := takeAttempt(t, l, []string{k}, []int{1}); w != 0 {
			t.Fatalf("first attempt for %s refused", k)
		}
	}
	for i := range 50 {
		if w := takeAttempt(t, l, []string{fmt.Sprintf("other-%d", i)}, []int{5}); w != 0 {
			t.Fatalf("new key %d refused", i)
		}
	}
	for _, k := range []string{"A", "B", "C"} {
		if w := takeAttempt(t, l, []string{k}, []int{1}); w <= 0 || w > limitWindow {
			t.Fatalf("%s: wait %v, want blocked for at most the window", k, w)
		}
	}
	// Expired entries start a new window.
	env.clock.Advance(limitWindow)
	if w := takeAttempt(t, l, []string{"A"}, []int{1}); w != 0 {
		t.Fatal("expired entry still blocking")
	}
}

// A refused attempt leaves none of its keys counted, and giveBack frees one
// attempt of a key.
func TestLimiterAllOrNothingAndGiveBack(t *testing.T) {
	t.Parallel()
	l := newTestEnv(t).srv.limiter
	takeAttempt(t, l, []string{"A"}, []int{1})
	if w := takeAttempt(t, l, []string{"E", "A"}, []int{1, 1}); w <= 0 {
		t.Fatal("attempt with a blocking key admitted")
	}
	if w := takeAttempt(t, l, []string{"E"}, []int{1}); w != 0 {
		t.Fatal("E was counted by the refused attempt")
	}

	takeAttempt(t, l, []string{"B5"}, []int{5})
	if err := l.giveBack(t.Context(), "B5"); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if w := takeAttempt(t, l, []string{"B5"}, []int{5}); w != 0 {
			t.Fatalf("attempt %d of 5 after a give-back refused", i+1)
		}
	}
	if w := takeAttempt(t, l, []string{"B5"}, []int{5}); w <= 0 {
		t.Fatal("sixth attempt admitted")
	}
}

// loginAs posts a login straight to the handler with a chosen client address.
func loginAs(h http.Handler, remote, username, password string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remote
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestClientIPBehindProxies(t *testing.T) {
	t.Parallel()
	trusted := []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16"), netip.MustParsePrefix("fd00:42::/32")}
	const proxy = "10.42.1.5:4000"
	tests := []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"one proxy", proxy, []string{"192.0.2.7"}, "192.0.2.7"},
		{"load balancer and ingress", proxy, []string{"192.0.2.7, 10.42.0.9"}, "192.0.2.7"},
		{"entries sent by the caller are ignored", proxy, []string{"198.51.100.1, 10.42.0.1, 192.0.2.7, 10.42.0.9"}, "192.0.2.7"},
		{"several header lines are one list", proxy, []string{"198.51.100.1", "192.0.2.7", "10.42.0.9"}, "192.0.2.7"},
		{"garbage from the caller is not reached", proxy, []string{"evil,, 192.0.2.7"}, "192.0.2.7"},
		{"garbage next to the proxy", proxy, []string{"192.0.2.7, evil"}, "10.42.1.5"},
		{"no header", proxy, nil, "10.42.1.5"},
		{"only proxies", proxy, []string{"10.42.0.9"}, "10.42.0.9"},
		{"IPv6 client by /64", proxy, []string{"2001:db8:1:2::9"}, "2001:db8:1:2::/64"},
		{"IPv4-mapped peer and client", "[::ffff:10.42.1.5]:4000", []string{"::ffff:192.0.2.7"}, "192.0.2.7"},
		{"untrusted peer cannot name a client", "203.0.113.4:4000", []string{"192.0.2.7"}, "203.0.113.4"},
		{"IPv6 proxies", "[fd00:42::5]:4000", []string{"198.51.100.1, 192.0.2.7, fd00:42::9"}, "192.0.2.7"},
		{"IPv6 client behind IPv6 proxies", "[fd00:42::5]:4000", []string{"2001:db8:1:2::9, fd00:42::9"}, "2001:db8:1:2::/64"},
		{"untrusted IPv6 peer cannot name a client", "[2001:db8:9::1]:4000", []string{"192.0.2.7"}, "2001:db8:9::/64"},
		{"hop with a port is not an address", proxy, []string{"192.0.2.7:5555"}, "10.42.1.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.remote
			r.Header["X-Forwarded-For"] = tt.xff
			if got := clientIP(r, trusted); got != tt.want {
				t.Errorf("clientIP = %q, want %q", got, tt.want)
			}
		})
	}
}

// A TRUSTED_PROXIES entry written in the IPv4-mapped form, as IPv6 logs show
// it, must still match the unmapped peer (#86).
func TestClientIPBehindMappedTrustedProxy(t *testing.T) {
	t.Parallel()
	trusted, err := parseTrustedProxies("::ffff:10.42.0.0/112")
	if err != nil {
		t.Fatalf("parseTrustedProxies: %v", err)
	}
	for _, remote := range []string{"10.42.1.5:4000", "[::ffff:10.42.1.5]:4000"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "192.0.2.7")
		if got := clientIP(r, trusted); got != "192.0.2.7" {
			t.Errorf("peer %s: clientIP = %q, want %q", remote, got, "192.0.2.7")
		}
	}
}

// The walk stops after maxForwardedHops entries (#99): a trusted peer that
// sends a longer chain of trusted addresses gets the hop at the cap as its
// key, never a deeper one, so the work is bounded however long the chain is.
func TestClientIPStopsAtForwardedHopCap(t *testing.T) {
	t.Parallel()
	trusted := []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}
	// A client behind ten trusted hops; read from the right, the 8th hop is
	// 10.42.0.3. The values are literal so that raising the cap fails too.
	chain := []string{"192.0.2.7", "10.42.0.1", "10.42.0.2", "10.42.0.3", "10.42.0.4",
		"10.42.0.5", "10.42.0.6", "10.42.0.7", "10.42.0.8", "10.42.0.9", "10.42.0.10"}
	const want = "10.42.0.3"
	tests := []struct {
		name string
		xff  []string
	}{
		{"one line", []string{strings.Join(chain, ", ")}},
		{"one hop per line", chain},
		{"several lines", []string{strings.Join(chain[:4], ", "), strings.Join(chain[4:], ", ")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = "10.42.1.5:4000"
			r.Header["X-Forwarded-For"] = tt.xff
			if got := clientIP(r, trusted); got != want {
				t.Errorf("clientIP = %q, want %q (the 8th hop, at the cap)", got, want)
			}
		})
	}
}

// A huge X-Forwarded-For must not cost memory in proportion to its size (#85):
// from an untrusted peer it is not read at all, and from a trusted one only a
// few hops at its right end are.
func TestClientIPHugeForwardedForAllocatesLittle(t *testing.T) {
	huge := []string{strings.Repeat(",", 1<<20)}
	trusted := []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}
	tests := []struct {
		name, remote string
		trusted      []netip.Prefix
	}{
		{"no trusted proxies", "203.0.113.4:4000", nil},
		{"untrusted peer", "203.0.113.4:4000", trusted},
		{"trusted peer", "10.42.1.5:4000", trusted},
	}
	for _, tt := range tests {
		r := httptest.NewRequest("POST", "/api/register", nil)
		r.RemoteAddr = tt.remote
		r.Header["X-Forwarded-For"] = huge
		const runs = 10
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range runs {
			clientIP(r, tt.trusted)
		}
		runtime.ReadMemStats(&after)
		if perCall := (after.TotalAlloc - before.TotalAlloc) / runs; perCall > 64<<10 {
			t.Errorf("%s: clientIP allocated %d bytes per call for a 1 MB header, want at most 64 KiB", tt.name, perCall)
		}
	}
}

// Behind a trusted proxy one client that uses up its attempts does not block
// the others, and cannot escape its limit by sending its own header.
func TestRegisterLimitPerClientBehindProxy(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16")}
	h := env.srv.Handler()
	// An invalid body still counts as an attempt and creates no account.
	attempt := func(xff string) int {
		req := httptest.NewRequest("POST", "/api/register", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", xff)
		req.RemoteAddr = "10.42.1.5:4000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := range registerPerIP {
		if code := attempt(fmt.Sprintf("198.51.100.%d, 192.0.2.7", i)); code != http.StatusBadRequest {
			t.Fatalf("attempt %d = %d, want 400", i+1, code)
		}
	}
	if code := attempt("198.51.100.200, 192.0.2.7"); code != http.StatusTooManyRequests {
		t.Fatalf("attempt over the limit = %d, want 429", code)
	}
	if code := attempt("192.0.2.8"); code != http.StatusBadRequest {
		t.Fatalf("another client = %d, want 400", code)
	}
}

func TestLoginLimitPerIPv6Prefix(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()
	h := env.srv.Handler()
	// Every attempt from another address of the same /64.
	for i := range loginPerUserIP {
		if rec := loginAs(h, fmt.Sprintf("[2001:db8:1:2::%x]:5000", i+1), u.Username, "wrong-password"); rec.Code != 401 {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	if rec := loginAs(h, "[2001:db8:1:2:ffff::9]:5000", u.Username, "wrong-password"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt from the same /64 = %d, want 429", rec.Code)
	}
	if rec := loginAs(h, "[2001:db8:1:3::1]:5000", u.Username, "password123"); rec.Code != 200 {
		t.Fatalf("login from another /64 = %d, want 200", rec.Code)
	}
}

func TestLoginLimitPerUsernameAcrossAddresses(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()
	h := env.srv.Handler()

	// The victim logged in on this device before the attack.
	first := loginAs(h, "192.0.2.1:1000", u.Username, "password123")
	if first.Code != 200 {
		t.Fatalf("login = %d", first.Code)
	}
	var device *http.Cookie
	for _, c := range first.Result().Cookies() {
		if c.Name == knownDeviceCookie {
			device = c
		}
	}
	if device == nil || !device.HttpOnly {
		t.Fatalf("no HttpOnly %s cookie after login: %v", knownDeviceCookie, first.Result().Cookies())
	}

	// A distributed attack: one failure per address, many addresses.
	for i := range loginPerUser {
		if rec := loginAs(h, fmt.Sprintf("198.51.100.%d:1000", i+1), u.Username, "wrong-password"); rec.Code != 401 {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	// Any new address is now throttled for this account, even with the right password.
	if rec := loginAs(h, "203.0.113.9:1000", u.Username, "password123"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("login from a new address after %d failures = %d, want 429", loginPerUser, rec.Code)
	}
	// The victim's own device is not locked out.
	if rec := loginAs(h, "203.0.113.10:1000", u.Username, "password123", device); rec.Code != 200 {
		t.Fatalf("login with the known-device cookie = %d, want 200", rec.Code)
	}
	// A known-device cookie is bound to its username and its signature.
	// nosemgrep: cookie-missing-secure, cookie-missing-httponly -- tampered request cookie sent by the test client, never set on a browser
	forged := &http.Cookie{Name: knownDeviceCookie, Value: device.Value + "x"}
	if rec := loginAs(h, "203.0.113.11:1000", u.Username, "password123", forged); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("login with a tampered cookie = %d, want 429", rec.Code)
	}
	// Other accounts are unaffected.
	_, other := env.registered()
	if rec := loginAs(h, "203.0.113.12:1000", other.Username, "password123"); rec.Code != 200 {
		t.Fatalf("other account = %d, want 200", rec.Code)
	}
	// The window passes.
	env.clock.Advance(limitWindow)
	if rec := loginAs(h, "203.0.113.13:1000", u.Username, "password123"); rec.Code != 200 {
		t.Fatalf("login after the window = %d, want 200", rec.Code)
	}
}

func TestKnownDeviceCookieChecks(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	s := &Server{JWTSecret: testSecret, Now: clock.Now}
	valid := s.knownDeviceValue("alice")
	req := func(v string) *http.Request {
		r := httptest.NewRequest("POST", "/api/login", nil)
		// nosemgrep: cookie-missing-secure, cookie-missing-httponly -- request-side httptest fixture, never reaches a browser
		r.AddCookie(&http.Cookie{Name: knownDeviceCookie, Value: v})
		return r
	}
	if !s.isKnownDevice(req(valid), "alice") {
		t.Fatal("valid cookie rejected")
	}
	for name, v := range map[string]string{
		"other user":    valid,
		"no signature":  strings.Split(valid, ".")[0],
		"bad signature": strings.Split(valid, ".")[0] + ".AAAA",
		"garbage":       "!!!",
		"other secret":  (&Server{JWTSecret: []byte("another-secret-0123456789abcdef0123"), Now: clock.Now}).knownDeviceValue("alice"),
	} {
		user := "alice"
		if name == "other user" {
			user = "bob"
		}
		if s.isKnownDevice(req(v), user) {
			t.Errorf("%s: accepted", name)
		}
	}
	clock.Advance(knownDeviceTTL + time.Second)
	if s.isKnownDevice(req(valid), "alice") {
		t.Fatal("expired cookie accepted")
	}
}

func TestSlowRequestBodyTimesOut(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.BodyReadTimeout = 200 * time.Millisecond
	conn, err := net.Dial("tcp", env.ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // test cleanup
	// Promise 100 bytes, send a few, then stall.
	if _, err := fmt.Fprint(conn, "POST /api/login HTTP/1.1\r\nHost: test\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"user"); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled body (the server kept waiting): %v", err)
	}
	if res.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("stalled body = %d, want 408", res.StatusCode)
	}
}
