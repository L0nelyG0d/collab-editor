package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var testSecret = []byte("test-only-secret-0123456789abcdef0123")

// fakeClock is an injectable application clock for expiry.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// testEnv is one server instance on the test database plus its clock.
type testEnv struct {
	t     *testing.T
	srv   *Server
	ts    *httptest.Server
	clock *fakeClock
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	clock := newFakeClock()
	srv := NewServer(testDB(t), testSecret, false)
	srv.Now = clock.Now
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.Shutdown) // runs first: closes the WebSocket connections
	return &testEnv{t: t, srv: srv, ts: ts, clock: clock}
}

// client is a browser-like HTTP client with its own cookie jar.
type client struct {
	t   *testing.T
	env *testEnv
	hc  *http.Client
	// Header is added to every request (for example Origin).
	Header http.Header
}

func (e *testEnv) client() *client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &client{t: e.t, env: e, hc: &http.Client{Jar: jar}, Header: http.Header{}}
}

type response struct {
	Code   int
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

// expect sends a request and fails the test unless it answers want.
func (c *client) expect(method, path string, body any, want int) response {
	c.t.Helper()
	r := c.do(method, path, body)
	if r.Code != want {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, r.Code, want, r.Raw)
	}
	return r
}

// expectBody sends a request and fails the test unless it answers code
// (0: any code) with each field in want equal to the response's.
func (c *client) expectBody(method, path string, body any, code int, want map[string]any) response {
	c.t.Helper()
	r := c.do(method, path, body)
	ok := code == 0 || r.Code == code
	for k, v := range want {
		ok = ok && r.Body[k] == v
	}
	if !ok {
		c.t.Fatalf("%s %s = %d %s, want %d with %v", method, path, r.Code, r.Raw, code, want)
	}
	return r
}

// do sends a request. body is JSON-encoded unless it is a string or nil;
// a JSON body gets Content-Type application/json unless hdr overrides it.
func (c *client) do(method, path string, body any, hdr ...string) response {
	c.t.Helper()
	var rd io.Reader
	isJSON := false
	switch b := body.(type) {
	case nil:
	case string:
		rd = bytes.NewBufferString(b)
		isJSON = true
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			c.t.Fatal(err)
		}
		rd = bytes.NewReader(buf)
		isJSON = true
	}
	req, err := http.NewRequestWithContext(context.Background(), method, c.env.ts.URL+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	for k, v := range c.Header {
		req.Header[k] = v
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close() //nolint:errcheck // response body is fully read below; close errors do not affect the test
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	r := response{Code: res.StatusCode, Header: res.Header, Raw: raw}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &r.Body); err != nil {
			c.t.Fatalf("%s %s: body %q is not a JSON object: %v", method, path, raw, err)
		}
	}
	return r
}

// cookie returns the session cookie the client holds, or "".
func (c *client) cookie() string {
	req, _ := http.NewRequest("GET", c.env.ts.URL, nil)
	for _, ck := range c.hc.Jar.Cookies(req.URL) {
		if ck.Name == sessionCookie {
			return ck.Value
		}
	}
	return ""
}

// uniqueName returns a fresh valid username.
func uniqueName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "t_" + hex.EncodeToString(b)
}

// cleanupUser removes a user and everything that references them.
func cleanupUser(t *testing.T, username string) {
	t.Helper()
	db := testDB(t)
	t.Cleanup(func() {
		ctx := context.Background()
		for _, q := range []string{
			"DELETE FROM documents WHERE owner_id = (SELECT id FROM users WHERE username = $1)",
			"DELETE FROM doc_versions WHERE author_id = (SELECT id FROM users WHERE username = $1)",
			"DELETE FROM users WHERE username = $1",
		} {
			if _, err := db.Exec(ctx, q, username); err != nil {
				t.Errorf("cleanup %s: %v", username, err)
			}
		}
	})
}

// registered returns a logged-in client for a new user.
func (e *testEnv) registered() (*client, userJSON) {
	e.t.Helper()
	c := e.client()
	name := uniqueName(e.t)
	cleanupUser(e.t, name)
	r := c.do("POST", "/api/register", map[string]string{"username": name, "password": "password123"})
	if r.Code != http.StatusCreated {
		e.t.Fatalf("register %s = %d %s", name, r.Code, r.Raw)
	}
	return c, userJSON{ID: int64(r.Body["id"].(float64)), Username: name}
}

// setCookieLine returns the Set-Cookie header line for cookie name, or "".
func setCookieLine(h http.Header, name string) string {
	for _, line := range h.Values("Set-Cookie") {
		if strings.HasPrefix(line, name+"=") {
			return line
		}
	}
	return ""
}

// expireRateLimits expires this fixture's database windows without waiting.
func (e *testEnv) expireRateLimits() {
	e.t.Helper()
	if _, err := e.srv.DB.Exec(e.t.Context(), "UPDATE rate_limits SET reset_at = statement_timestamp() WHERE starts_with(key, $1)", e.srv.limiter.prefix); err != nil {
		e.t.Fatal(err)
	}
}
