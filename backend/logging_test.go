package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

// logBuffer collects log output written from several goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// records decodes every line; each must be one JSON object.
func (b *logBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// find returns the records with msg and route (route "" matches any).
func (b *logBuffer) find(t *testing.T, msg, route string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, rec := range b.records(t) {
		if rec["msg"] == msg && (route == "" || rec["route"] == route) {
			out = append(out, rec)
		}
	}
	return out
}

// wait polls until find returns n records.
func (b *logBuffer) wait(t *testing.T, msg, route string, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs := b.find(t, msg, route)
		if len(recs) >= n || time.Now().After(deadline) {
			if len(recs) != n {
				t.Fatalf("%d %q records for %q, want %d:\n%s", len(recs), msg, route, n, b.String())
			}
			return recs
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// newLoggedEnv is newTestEnv with the server's logs captured.
func newLoggedEnv(t *testing.T, db *pgxpool.Pool) (*testEnv, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	clock := newFakeClock()
	srv := NewServer(db, testSecret, false)
	srv.Now = clock.Now
	srv.Log = newLogger(logs)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.Shutdown)
	return &testEnv{t: t, srv: srv, ts: ts, clock: clock}, logs
}

// closedDB returns a closed pool: every query fails, nothing connects.
func closedDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	return db
}

// rawGet sends a GET whose answer need not be JSON; hdr adds headers.
func rawGet(t *testing.T, env *testEnv, path string, hdr ...string) {
	t.Helper()
	req, err := http.NewRequest("GET", env.ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close() //nolint:errcheck // only the log record matters
}

var hexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

const (
	inTrace     = "4bf92f3577b34da6a3ce929d0e0e4736"
	inParent    = "00f067aa0ba902b7"
	inRequestID = "req-7f3c2a91-test"
)

// checkCompletion checks the fields every completion record has.
func checkCompletion(t *testing.T, rec map[string]any, method string, status int) {
	t.Helper()
	if rec["method"] != method || rec["status"] != float64(status) {
		t.Errorf("record %v: want method %s status %d", rec, method, status)
	}
	if d, ok := rec["duration_ms"].(float64); !ok || d < 0 {
		t.Errorf("record %v: bad duration_ms", rec)
	}
	for _, k := range []string{"request_id", "trace_id", "time", "level"} {
		if s, _ := rec[k].(string); s == "" {
			t.Errorf("record %v: missing %s", rec, k)
		}
	}
}

func TestTraceparentValidation(t *testing.T) {
	t.Parallel()
	valid := "00-" + inTrace + "-" + inParent + "-01"
	if id, ok := traceIDFrom(valid); !ok || id != inTrace {
		t.Errorf("traceIDFrom(%q) = %q, %v", valid, id, ok)
	}
	if id, ok := traceIDFrom("01-" + inTrace + "-" + inParent + "-01-future"); !ok || id != inTrace {
		t.Errorf("later version with extra field: %q, %v", id, ok)
	}
	for _, h := range []string{
		"",
		"garbage",
		"ff-" + inTrace + "-" + inParent + "-01", // forbidden version
		"00-" + inTrace + "-" + inParent + "-01-extra",            // version 00 has no extra fields
		"00-" + strings.ToUpper(inTrace) + "-" + inParent + "-01", // uppercase hex
		"00-" + zeroTraceID + "-" + inParent + "-01",
		"00-" + inTrace + "-" + zeroParentID + "-01",
		"00-" + inTrace[:31] + "-" + inParent + "-01",
	} {
		if id, ok := traceIDFrom(h); ok {
			t.Errorf("traceIDFrom(%q) accepted: %q", h, id)
		}
	}
	for h, want := range map[string]bool{
		inRequestID:                            true,
		"0b5e9a4c-62b1-4c1e-9f0e-2f1d3c4b5a69": true,
		"short":                                false,
		"has space in it":                      false,
		"<script>alert(1)</script>":            false,
		"alice@example.com":                    false,
		strings.Repeat("a", 65):                false,
		"-leading-dash":                        false,
	} {
		if _, ok := requestIDFrom(h); ok != want {
			t.Errorf("requestIDFrom(%q) = %v, want %v", h, ok, want)
		}
	}
}

func TestLogsHTTPAnonymousWithIncomingIDs(t *testing.T) {
	t.Parallel()
	env, logs := newLoggedEnv(t, closedDB(t))
	c := env.client()
	c.do("GET", "/api/me", nil, "traceparent", "00-"+inTrace+"-"+inParent+"-01", "X-Request-ID", inRequestID)

	rec := logs.wait(t, "http request", "GET /api/me", 1)[0]
	checkCompletion(t, rec, "GET", http.StatusUnauthorized)
	if rec["trace_id"] != inTrace || rec["request_id"] != inRequestID {
		t.Errorf("IDs not propagated: %v", rec)
	}
	if _, ok := rec["user_id"]; ok {
		t.Errorf("anonymous request has user_id: %v", rec)
	}
}

func TestLogsGeneratedIDsAndUnmatchedRoute(t *testing.T) {
	t.Parallel()
	env, logs := newLoggedEnv(t, closedDB(t))
	c := env.client()
	badTrace := "00-not-a-trace-id-SECRETMARK"
	badReq := "evil value SECRETMARK"
	rawGet(t, env, "/nowhere/at/all", "traceparent", badTrace, "X-Request-ID", badReq)
	rawGet(t, env, "/nowhere/else")
	// Rejected by guardWrites before the mux runs: still the matched pattern.
	c.do("POST", "/api/documents", nil, "Origin", "http://evil.example")

	recs := logs.wait(t, "http request", unmatchedRoute, 2)
	for _, rec := range recs {
		checkCompletion(t, rec, "GET", http.StatusNotFound)
		if !hexID.MatchString(rec["trace_id"].(string)) || !hexID.MatchString(rec["request_id"].(string)) {
			t.Errorf("generated IDs malformed: %v", rec)
		}
	}
	if recs[0]["request_id"] == recs[1]["request_id"] || recs[0]["trace_id"] == recs[1]["trace_id"] {
		t.Errorf("generated IDs repeat: %v", recs)
	}
	checkCompletion(t, logs.wait(t, "http request", "POST /api/documents", 1)[0], "POST", http.StatusForbidden)
	if strings.Contains(logs.String(), "SECRETMARK") {
		t.Errorf("header value echoed into logs:\n%s", logs.String())
	}
}

func TestLogsAuthenticatedHTTPAndWebSocketWithoutSecrets(t *testing.T) {
	t.Parallel()
	env, logs := newLoggedEnv(t, testDB(t))
	c := env.client()
	name := uniqueName(t)
	cleanupUser(t, name)
	const password = "Pa55word-FIXTURE-secret"
	r := c.do("POST", "/api/register", map[string]string{"username": name, "password": password})
	if r.Code != http.StatusCreated {
		t.Fatalf("register = %d %s", r.Code, r.Raw)
	}
	userID := r.Body["id"].(float64)
	const title = "Quarterly CONTENT-FIXTURE plan"
	doc := c.expect("POST", "/api/documents", map[string]string{"title": title}, http.StatusCreated)
	docID := doc.Body["id"].(string)

	reg := logs.wait(t, "http request", "POST /api/register", 1)[0]
	checkCompletion(t, reg, "POST", http.StatusCreated)
	if reg["user_id"] != userID {
		t.Errorf("register record user_id = %v, want %v", reg["user_id"], userID)
	}
	create := logs.wait(t, "http request", "POST /api/documents", 1)[0]
	checkCompletion(t, create, "POST", http.StatusCreated)
	if create["user_id"] != userID {
		t.Errorf("authenticated record user_id = %v, want %v", create["user_id"], userID)
	}

	ws, res, err := env.dial(c, docID, "traceparent", "00-"+inTrace+"-"+inParent+"-01", "X-Request-ID", inRequestID)
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, res)
	}
	ws.readSync()
	ws.send(updateFrame(1, "SYNC-CONTENT-FIXTURE"))
	ws.expectAck(1)
	if n := len(logs.find(t, "websocket session", "")); n != 0 {
		t.Fatalf("session logged before it ended: %d", n)
	}
	ws.conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck // the record below is what matters

	route := "GET /api/documents/{id}/ws"
	rec := logs.wait(t, "websocket session", route, 1)[0]
	checkCompletion(t, rec, "GET", http.StatusSwitchingProtocols)
	if rec["trace_id"] != inTrace || rec["request_id"] != inRequestID || rec["user_id"] != userID {
		t.Errorf("session record IDs: %v", rec)
	}
	if n := len(logs.find(t, "http request", route)); n != 0 {
		t.Errorf("upgraded session also logged as %d plain requests", n)
	}

	out := logs.String()
	for _, secret := range []string{password, name, c.cookie(), "CONTENT-FIXTURE", sessionCookie + "="} {
		if strings.Contains(out, secret) {
			t.Errorf("logs contain %q:\n%s", secret, out)
		}
	}
}

func TestLogsWebSocketHandshakeRejectedIsAnHTTPRequest(t *testing.T) {
	t.Parallel()
	env, logs := newLoggedEnv(t, closedDB(t))
	if _, _, err := env.dial(env.client(), "00000000-0000-0000-0000-000000000000"); err == nil {
		t.Fatal("anonymous dial succeeded")
	}
	rec := logs.wait(t, "http request", "GET /api/documents/{id}/ws", 1)[0]
	checkCompletion(t, rec, "GET", http.StatusUnauthorized)
}

func TestLogsErrorCorrelation(t *testing.T) {
	t.Parallel()
	// A closed pool makes the health check fail: its error log and the
	// completion record carry the same IDs.
	env, logs := newLoggedEnv(t, closedDB(t))
	env.client().do("GET", "/healthz", nil, "traceparent", "00-"+inTrace+"-"+inParent+"-01")

	done := logs.wait(t, "http request", "GET /healthz", 1)[0]
	checkCompletion(t, done, "GET", http.StatusServiceUnavailable)
	if done["level"] != "ERROR" {
		t.Errorf("5xx completion level = %v", done["level"])
	}
	errRec := logs.wait(t, "healthz: database ping", "", 1)[0]
	if errRec["request_id"] != done["request_id"] || errRec["trace_id"] != inTrace || errRec["error"] == "" {
		t.Errorf("error record %v not correlated with %v", errRec, done)
	}

	// internalError carries the authenticated user too.
	logs2 := &logBuffer{}
	rl := &requestLog{base: newLogger(logs2), requestID: inRequestID, traceID: inTrace, userID: 42}
	req := httptest.NewRequest("GET", "/api/documents", nil)
	req = req.WithContext(context.WithValue(req.Context(), requestLogKey{}, rl))
	rr := httptest.NewRecorder()
	internalError(rr, req, errors.New("boom"))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("internalError status %d", rr.Code)
	}
	rec := logs2.wait(t, "internal error", "", 1)[0]
	if rec["request_id"] != inRequestID || rec["trace_id"] != inTrace || rec["user_id"] != float64(42) || rec["error"] != "boom" || rec["level"] != "ERROR" {
		t.Errorf("internal error record: %v", rec)
	}
}
