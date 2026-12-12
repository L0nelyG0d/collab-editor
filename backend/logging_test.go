package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// panicMarker is in every panic value below; it must never reach the logs.
const panicMarker = "PANIC-VALUE-SECRET"

// panicEnv serves h behind logRequests on route GET /boom. JSON logs go to
// the first buffer; net/http's own error log (where an unrecovered panic is
// printed as plain text) goes to the second.
func panicEnv(t *testing.T, h http.HandlerFunc) (string, *logBuffer, *logBuffer) {
	t.Helper()
	return panicEnvWrapped(t, h, func(next http.Handler) http.Handler { return next })
}

// panicEnvWrapped is panicEnv with outer middleware wrap around logRequests.
func panicEnvWrapped(t *testing.T, h http.HandlerFunc, wrap func(http.Handler) http.Handler) (string, *logBuffer, *logBuffer) {
	t.Helper()
	logs, httpErrs := &logBuffer{}, &logBuffer{}
	srv := NewServer(closedDB(t), testSecret, false)
	srv.Log = newLogger(logs)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", h)
	ts := httptest.NewUnstartedServer(wrap(srv.logRequests(mux, mux)))
	ts.Config.ErrorLog = log.New(httpErrs, "", 0)
	ts.Start()
	t.Cleanup(ts.Close)
	return ts.URL + "/boom", logs, httpErrs
}

// getWithIDs sends GET url with the incoming trace and request IDs and
// returns the status and body, or the transport error.
func getWithIDs(t *testing.T, url string) (int, string, error) {
	t.Helper()
	status, _, body, err := getWithIDsHeaders(t, url)
	return status, body, err
}

// getWithIDsHeaders is getWithIDs that also returns the response headers.
func getWithIDsHeaders(t *testing.T, url string) (int, http.Header, string, error) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-"+inTrace+"-"+inParent+"-01")
	req.Header.Set("X-Request-ID", inRequestID)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer res.Body.Close() //nolint:errcheck // read below
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(body), err
}

// checkPanicLogs checks the completion record of a panicking request: one,
// status 500, level ERROR, with the incoming IDs and user 42; and that
// neither the panic value, a stack nor a net/http panic line was logged.
func checkPanicLogs(t *testing.T, logs, httpErrs *logBuffer) {
	t.Helper()
	rec := logs.wait(t, "http request", "GET /boom", 1)[0]
	checkCompletion(t, rec, "GET", http.StatusInternalServerError)
	if rec["level"] != "ERROR" || rec["request_id"] != inRequestID || rec["trace_id"] != inTrace || rec["user_id"] != float64(42) {
		t.Errorf("panic completion record: %v", rec)
	}
	out := logs.String()
	for _, leak := range []string{panicMarker, "goroutine "} {
		if strings.Contains(out, leak) {
			t.Errorf("logs contain %q:\n%s", leak, out)
		}
	}
	for _, r := range logs.records(t) {
		if r["level"] == "INFO" && strings.Contains(r["msg"].(string), "panic") {
			t.Errorf("INFO-level panic record: %v", r)
		}
	}
	if s := httpErrs.String(); s != "" {
		t.Errorf("net/http logged the panic as plain text:\n%s", s)
	}
}

func TestLogsHandlerPanicBeforeResponse(t *testing.T) {
	t.Parallel()
	url, logs, httpErrs := panicEnv(t, func(_ http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		panic(errors.New(panicMarker))
	})
	status, body, err := getWithIDs(t, url)

	checkPanicLogs(t, logs, httpErrs)
	if err != nil || status != http.StatusInternalServerError || !strings.Contains(body, "internal error") || strings.Contains(body, panicMarker) {
		t.Errorf("response = %d %q %v, want 500 internal error", status, body, err)
	}
	errRec := logs.wait(t, "handler panic", "", 1)[0]
	if errRec["level"] != "ERROR" || errRec["request_id"] != inRequestID || errRec["trace_id"] != inTrace || errRec["user_id"] != float64(42) {
		t.Errorf("panic error record not correlated: %v", errRec)
	}
	if errRec["panic_type"] != "*errors.errorString" {
		t.Errorf("panic_type = %v, want *errors.errorString", errRec["panic_type"])
	}
	if loc, _ := errRec["location"].(string); !strings.Contains(loc, "logging_test.go:") {
		t.Errorf("location = %q, want the panicking line in logging_test.go", loc)
	}
}

func TestLogsHandlerPanicAfterResponseStarted(t *testing.T) {
	t.Parallel()
	// The status line is already sent: the connection is aborted, as
	// net/http does for an unrecovered panic, so the body is truncated.
	url, logs, httpErrs := panicEnv(t, func(w http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		http.NewResponseController(w).Flush() //nolint:errcheck // flushed so the status is sent
		panic(panicMarker)
	})
	status, _, err := getWithIDs(t, url)

	checkPanicLogs(t, logs, httpErrs)
	if err == nil {
		t.Errorf("response %d completed normally, want an aborted connection", status)
	}
	if errRec := logs.wait(t, "handler panic", "", 1)[0]; errRec["panic_type"] != "string" || errRec["request_id"] != inRequestID {
		t.Errorf("panic error record: %v", errRec)
	}
}

func TestLogsHandlerAbortIsRepanicked(t *testing.T) {
	t.Parallel()
	url, logs, httpErrs := panicEnv(t, func(_ http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		panic(http.ErrAbortHandler)
	})
	if _, _, err := getWithIDs(t, url); err == nil {
		t.Error("aborted request answered")
	}
	checkPanicLogs(t, logs, httpErrs)
	if n := len(logs.find(t, "handler panic", "")); n != 0 {
		t.Errorf("deliberate abort logged as %d panics", n)
	}
}

// TestLogsHandlerPanicRepanicValue calls the middleware directly to see what
// it panics with: http.ErrAbortHandler unchanged, and ErrAbortHandler in
// place of any value once the response has started.
func TestLogsHandlerPanicRepanicValue(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]http.HandlerFunc{
		"abort": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"started": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic(panicMarker)
		},
	} {
		srv := NewServer(closedDB(t), testSecret, false)
		srv.Log = newLogger(&logBuffer{})
		mux := http.NewServeMux()
		mux.Handle("GET /boom", h)
		got := func() (p any) {
			defer func() { p = recover() }()
			srv.logRequests(mux, mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/boom", nil))
			return nil
		}()
		if got != http.ErrAbortHandler {
			t.Errorf("%s: middleware panicked with %v, want http.ErrAbortHandler", name, got)
		}
	}
}

// TestLogsHandlerPanicDropsStagedHeaders: the recovered 500 sends none of the
// headers the handler set before panicking (#147), only what the 500 needs
// and what outer middleware set before logRequests ran.
func TestLogsHandlerPanicDropsStagedHeaders(t *testing.T) {
	t.Parallel()
	outer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}
	url, logs, httpErrs := panicEnvWrapped(t, func(w http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		h := w.Header()
		h.Set("Set-Cookie", "session=staged; Path=/")
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("Content-Length", "1000")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Disposition", "attachment; filename=doc.txt")
		h.Set("Content-Type", "text/plain")
		h.Set("X-Staged", "1")
		panic(panicMarker)
	}, outer)
	status, hdr, body, err := getWithIDsHeaders(t, url)

	checkPanicLogs(t, logs, httpErrs)
	if err != nil || status != http.StatusInternalServerError || !strings.Contains(body, `"internal error"`) {
		t.Fatalf("response = %d %q %v, want a readable 500 internal error", status, body, err)
	}
	for _, k := range []string{"Set-Cookie", "Cache-Control", "Content-Encoding", "Content-Disposition", "X-Staged"} {
		if v := hdr.Values(k); len(v) != 0 {
			t.Errorf("500 sent the handler's staged %s: %q", k, v)
		}
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if v := hdr.Get("X-Content-Type-Options"); v != "nosniff" {
		t.Errorf("outer middleware header X-Content-Type-Options = %q, want nosniff", v)
	}
}

// TestLogsHandlerPanicAfterFlush: a flush sends the 200 status line, so a
// later panic aborts the connection instead of writing an error body after
// it (#148), and net/http logs nothing.
func TestLogsHandlerPanicAfterFlush(t *testing.T) {
	t.Parallel()
	url, logs, httpErrs := panicEnv(t, func(w http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		http.NewResponseController(w).Flush() //nolint:errcheck // flushed so the status is sent
		panic(panicMarker)
	})
	status, body, err := getWithIDs(t, url)

	checkPanicLogs(t, logs, httpErrs)
	if err == nil {
		t.Errorf("response %d %q completed normally, want an aborted connection", status, body)
	}
	if errRec := logs.wait(t, "handler panic", "", 1)[0]; errRec["level"] != "ERROR" || errRec["request_id"] != inRequestID || errRec["trace_id"] != inTrace {
		t.Errorf("panic error record: %v", errRec)
	}
}

// TestLogsHandlerPanicAfterHijack: a panic after a hijack (as after a
// WebSocket upgrade) gets a "websocket session" completion record with
// status 500, level ERROR and the IDs, and the middleware re-panics with
// http.ErrAbortHandler so net/http logs nothing. net/http does not close a
// hijacked connection; the test closes both ends itself.
func TestLogsHandlerPanicAfterHijack(t *testing.T) {
	t.Parallel()
	p, logs, httpErrs := hijackThenPanic(t)
	if p != http.ErrAbortHandler { //nolint:errorlint // net/http compares the value itself
		t.Errorf("middleware panicked with %v, want http.ErrAbortHandler", p)
	}
	rec := logs.wait(t, "websocket session", "GET /boom", 1)[0]
	checkCompletion(t, rec, "GET", http.StatusInternalServerError)
	if rec["level"] != "ERROR" || rec["request_id"] != inRequestID || rec["trace_id"] != inTrace || rec["user_id"] != float64(42) {
		t.Errorf("hijack panic completion record: %v", rec)
	}
	if errRec := logs.wait(t, "handler panic", "", 1)[0]; errRec["level"] != "ERROR" || errRec["request_id"] != inRequestID || errRec["panic_type"] != "string" {
		t.Errorf("panic error record: %v", errRec)
	}
	if n := len(logs.find(t, "http request", "GET /boom")); n != 0 {
		t.Errorf("%d extra http request records", n)
	}
	if out := logs.String(); strings.Contains(out, panicMarker) || strings.Contains(out, "goroutine ") {
		t.Errorf("logs leak the panic:\n%s", out)
	}
	if s := httpErrs.String(); s != "" {
		t.Errorf("net/http logged:\n%s", s)
	}
}

// hijackThenPanic sends GET /boom with the incoming IDs to a handler that
// hijacks the connection and panics. It returns what logRequests panicked
// with (recorded by an outer handler), and the two log buffers.
func hijackThenPanic(t *testing.T) (any, *logBuffer, *logBuffer) {
	t.Helper()
	repanic := make(chan any, 1)
	conns := make(chan net.Conn, 1)
	outer := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				p := recover()
				repanic <- p
				if p != nil {
					panic(p)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
	rawURL, logs, httpErrs := panicEnvWrapped(t, func(w http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		conns <- conn
		panic(panicMarker)
	}, outer)
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	_, err = io.WriteString(client, "GET /boom HTTP/1.1\r\nHost: "+u.Host+
		"\r\ntraceparent: 00-"+inTrace+"-"+inParent+"-01\r\nX-Request-ID: "+inRequestID+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	timeout := time.After(5 * time.Second)
	select {
	case c := <-conns:
		t.Cleanup(func() { _ = c.Close() })
	case <-timeout:
		t.Fatal("handler did not hijack")
	}
	select {
	case p := <-repanic:
		return p, logs, httpErrs
	case <-timeout:
		t.Fatal("middleware did not return")
		return nil, nil, nil
	}
}

// TestLogsWebSocketPanicAfterAccept (#149): a handler that accepts a
// WebSocket, defers closing it and then panics gets one "websocket session"
// record with status 500 and level ERROR and one "handler panic" record,
// net/http logs nothing, and the client sees the connection close quickly
// instead of waiting for its own deadline.
func TestLogsWebSocketPanicAfterAccept(t *testing.T) {
	t.Parallel()
	rawURL, logs, httpErrs := panicEnv(t, func(w http.ResponseWriter, r *http.Request) {
		setLogUser(r.Context(), 42)
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow() //nolint:errcheck // the deferred close under test
		panic(panicMarker)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h := http.Header{}
	h.Set("traceparent", "00-"+inTrace+"-"+inParent+"-01")
	h.Set("X-Request-ID", inRequestID)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(rawURL, "http"), &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow() //nolint:errcheck // test cleanup
	readCtx, readCancel := context.WithTimeout(context.Background(), time.Second)
	defer readCancel()
	if _, _, err := conn.Read(readCtx); err == nil || errors.Is(err, context.DeadlineExceeded) || readCtx.Err() != nil {
		t.Fatalf("read after the panic: %v, want the connection closed within 1 s", err)
	}

	rec := logs.wait(t, "websocket session", "GET /boom", 1)[0]
	checkCompletion(t, rec, "GET", http.StatusInternalServerError)
	if rec["level"] != "ERROR" || rec["request_id"] != inRequestID || rec["trace_id"] != inTrace {
		t.Errorf("websocket panic completion record: %v", rec)
	}
	if errRec := logs.wait(t, "handler panic", "", 1)[0]; errRec["level"] != "ERROR" || errRec["panic_type"] != "string" {
		t.Errorf("panic error record: %v", errRec)
	}
	if n := len(logs.find(t, "websocket session", "GET /boom")); n != 1 {
		t.Errorf("%d websocket session records, want 1", n)
	}
	if s := httpErrs.String(); s != "" {
		t.Errorf("net/http logged:\n%s", s)
	}
}
