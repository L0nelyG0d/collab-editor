package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
		if got := clientIP(r); got != tt.want {
			t.Errorf("clientIP(%q) = %q, want %q", tt.remote, got, tt.want)
		}
	}
}

func TestLimiterEvictionKeepsBlockingEntries(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()

	// Every slot holds a blocking entry: a new key is refused, none is evicted.
	l := newLimiter(clock.Now)
	l.maxKeys = 3
	for _, k := range []string{"A", "B", "C"} {
		if w := l.take([]string{k}, []int{1}); w != 0 {
			t.Fatalf("first attempt for %s refused", k)
		}
	}
	if w := l.take([]string{"D"}, []int{1}); w <= 0 {
		t.Fatal("new key admitted although that meant evicting a blocking entry")
	}
	for _, k := range []string{"A", "B", "C"} {
		if w := l.take([]string{k}, []int{1}); w <= 0 {
			t.Fatalf("%s is no longer blocked: it was evicted", k)
		}
	}

	// A non-blocking entry is evicted to make room; blocking ones stay.
	l = newLimiter(clock.Now)
	l.maxKeys = 3
	l.take([]string{"A"}, []int{1})
	l.take([]string{"B"}, []int{5}) // 1 of 5: not blocking
	l.take([]string{"C"}, []int{1})
	if w := l.take([]string{"D"}, []int{1}); w != 0 {
		t.Fatal("new key refused although a non-blocking entry could be evicted")
	}
	for _, k := range []string{"A", "C"} {
		if w := l.take([]string{k}, []int{1}); w <= 0 {
			t.Fatalf("blocking entry %s was evicted", k)
		}
	}

	// Expired entries free their slots.
	clock.Advance(limitWindow)
	if w := l.take([]string{"E"}, []int{1}); w != 0 {
		t.Fatal("expired entries did not free a slot")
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
