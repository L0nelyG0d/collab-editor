package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Structured logging: every log line is one JSON object on stdout. Each HTTP
// request, and each upgraded WebSocket session, ends with one completion
// record carrying request_id and trace_id (and user_id once authenticated);
// error logs about that request carry the same IDs. Logs never hold tokens,
// passwords, cookies, document content or usernames, and header values are
// only used after validation.

// newLogger returns the service's JSON logger writing to w.
func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, nil))
}

// unmatchedRoute is the route of a request that matches no pattern.
const unmatchedRoute = "unmatched"

var (
	// traceparentRe is the W3C Trace Context header: version, trace ID,
	// parent ID, flags, and further fields for versions after 00.
	traceparentRe = regexp.MustCompile(`^([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-[0-9a-f]{2}(-.*)?$`)
	// requestIDRe accepts the usual request ID shapes (UUIDs, hex, base32/64
	// URL tokens) and nothing that could carry free text.
	requestIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{7,63}$`)
)

const (
	zeroTraceID  = "00000000000000000000000000000000"
	zeroParentID = "0000000000000000"
)

// traceIDFrom returns the trace ID of a valid traceparent header.
func traceIDFrom(h string) (string, bool) {
	m := traceparentRe.FindStringSubmatch(h)
	if m == nil || m[1] == "ff" || (m[1] == "00" && m[4] != "") {
		return "", false
	}
	if m[2] == zeroTraceID || m[3] == zeroParentID {
		return "", false
	}
	return m[2], true
}

// requestIDFrom returns the X-Request-ID header when it has a safe shape.
func requestIDFrom(h string) (string, bool) {
	return h, requestIDRe.MatchString(h)
}

// newID returns 16 random bytes in hex (the size of a W3C trace ID).
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand, Go 1.24+)
	return hex.EncodeToString(b)
}

// requestLog holds the IDs of one request. With tracing on (tracing.go)
// traceID and spanID are those of the request's server span.
type requestLog struct {
	base      *slog.Logger
	requestID string
	traceID   string
	spanID    string // "" while tracing is off
	userID    int64  // set by requireAuth; 0 while anonymous
}

func newRequestLog(r *http.Request, base *slog.Logger) *requestLog {
	l := &requestLog{base: base}
	var ok bool
	if l.traceID, ok = traceIDFrom(r.Header.Get("traceparent")); !ok {
		l.traceID = newID()
	}
	if l.requestID, ok = requestIDFrom(r.Header.Get("X-Request-ID")); !ok {
		l.requestID = newID()
	}
	return l
}

// logger returns the base logger with the request's IDs.
func (l *requestLog) logger() *slog.Logger {
	lg := l.base.With(slog.String("request_id", l.requestID), slog.String("trace_id", l.traceID))
	if l.spanID != "" {
		lg = lg.With(slog.String("span_id", l.spanID))
	}
	if l.userID != 0 {
		lg = lg.With(slog.Int64("user_id", l.userID))
	}
	return lg
}

type requestLogKey struct{}

func requestLogFrom(ctx context.Context) *requestLog {
	l, _ := ctx.Value(requestLogKey{}).(*requestLog)
	return l
}

// requestLogger returns the logger of the request ctx belongs to, or the
// default logger outside a request.
func requestLogger(ctx context.Context) *slog.Logger {
	if l := requestLogFrom(ctx); l != nil {
		return l.logger()
	}
	return slog.Default()
}

// writerLogger is requestLogger for code that only has the ResponseWriter.
func writerLogger(w http.ResponseWriter) *slog.Logger {
	if sw, ok := w.(*statusWriter); ok {
		return sw.rl.logger()
	}
	return slog.Default()
}

// setLogUser records the authenticated user of the request.
func setLogUser(ctx context.Context, userID int64) {
	if l := requestLogFrom(ctx); l != nil {
		l.userID = userID
	}
}

// statusWriter records the response status (also once a flush has sent the
// status line) and whether the connection was hijacked (a WebSocket upgrade).
// outer holds the headers set before logRequests ran, by outer middleware.
// Unwrap keeps http.ResponseController working (read deadlines).
// onHijack, when set, runs after a successful hijack (it ends the
// request's span at a WebSocket upgrade).
type statusWriter struct {
	http.ResponseWriter
	rl       *requestLog
	outer    http.Header
	status   int
	hijacked bool
	onHijack func()
}

func (w *statusWriter) WriteHeader(code int) {
	// 1xx other than 101 are informational; the final status follows.
	if w.status == 0 || (w.status < 200 && w.status != http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	// A flush sends the header, with status 200 if none was set.
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err == nil && w.status == 0 {
		w.status = http.StatusOK
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.hijacked = true
		if w.onHijack != nil {
			w.onHijack()
		}
	}
	return conn, brw, err
}

// knownMethods are logged as sent; any other method is logged as OTHER.
var knownMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodOptions: true,
	http.MethodConnect: true, http.MethodTrace: true,
}

func logMethod(m string) string {
	if knownMethods[m] {
		return m
	}
	return "OTHER"
}

// routePattern returns the mux pattern that matched r, also for requests
// answered before the mux ran (guardWrites), else unmatchedRoute.
func routePattern(mux *http.ServeMux, r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	if _, p := mux.Handler(r); p != "" {
		return p
	}
	return unmatchedRoute
}

// logRequests gives every request its IDs and writes its completion record:
// "http request", or "websocket session" (status 101) once the handler of an
// upgraded connection returns at the end of the session.
//
// A handler panic is recovered here so that it is logged with the request's
// IDs instead of as net/http's plain-text line: the completion record then
// has status 500 and level ERROR, and a "handler panic" error record names
// the panic's type and location, never its value. When nothing was sent yet
// the client gets a 500 that carries none of the headers the handler set,
// only those set before logRequests ran. Once the status line was sent
// (WriteHeader, Write or Flush) the middleware re-panics with
// http.ErrAbortHandler and net/http aborts the connection without logging.
// After a hijack (WebSocket upgrade) net/http no longer owns the connection,
// so the re-panic does not close it; closing it is the handler's job.
// http.ErrAbortHandler is re-panicked unchanged.
//
// With tracing on (Server.Tracer) every request but /healthz also gets a
// server span (tracing.go), ended with the completion record, or at the
// upgrade for a WebSocket: the span covers the handshake, not the session.
func (s *Server) logRequests(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rl := newRequestLog(r, s.logger())
		sw := &statusWriter{ResponseWriter: w, rl: rl, outer: w.Header().Clone()}
		ctx := context.WithValue(r.Context(), requestLogKey{}, rl)
		var span trace.Span
		if s.Tracer != nil && r.URL.Path != "/healthz" {
			ctx, span = s.startServerSpan(ctx, r, rl)
		}
		r = r.WithContext(ctx)
		if span != nil {
			sw.onHijack = func() { endServerSpan(span, r.Method, routePattern(mux, r), http.StatusSwitchingProtocols) }
		}
		defer func() {
			p := recover()
			var repanic any
			if p != nil {
				repanic = recoverHandler(sw, r, p)
			}
			route := routePattern(mux, r)
			status := logCompletion(sw, r, route, p != nil, start)
			if span != nil && !sw.hijacked {
				endServerSpan(span, r.Method, route, status)
			}
			if repanic != nil {
				panic(repanic)
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// logCompletion writes the completion record of r and returns its status.
func logCompletion(sw *statusWriter, r *http.Request, route string, panicked bool, start time.Time) int {
	status, msg, level := sw.status, "http request", slog.LevelInfo
	if status == 0 {
		status = http.StatusOK
	}
	if panicked {
		status = http.StatusInternalServerError
	}
	if sw.hijacked {
		msg = "websocket session"
	}
	if status >= 500 {
		level = slog.LevelError
	}
	sw.rl.logger().LogAttrs(r.Context(), level, msg,
		slog.String("method", logMethod(r.Method)),
		slog.String("route", route),
		slog.Int("status", status),
		slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
	)
	return status
}

// recoverHandler handles the panic value p of the handler of r. It returns
// what to re-panic with: p itself for http.ErrAbortHandler,
// http.ErrAbortHandler when the response has started or the connection was
// hijacked (net/http then logs nothing; it aborts a connection it still
// owns), or nil once it has answered 500.
func recoverHandler(sw *statusWriter, r *http.Request, p any) any {
	if p == http.ErrAbortHandler { //nolint:errorlint // net/http compares the value itself
		return p
	}
	sw.rl.logger().LogAttrs(r.Context(), slog.LevelError, "handler panic",
		slog.String("panic_type", fmt.Sprintf("%T", p)),
		slog.String("location", panicLocation()),
	)
	if sw.status != 0 || sw.hijacked {
		return http.ErrAbortHandler
	}
	// Drop what the handler staged (cookies, caching, length, encoding).
	h := sw.Header()
	clear(h)
	for k, v := range sw.outer {
		h[k] = v
	}
	writeError(sw, http.StatusInternalServerError, "internal error")
	return nil
}

// panicLocation returns "function file:line" of the code that panicked,
// called while the panic is being recovered: the first frame below
// runtime.gopanic that is not in the runtime (nil dereferences and index
// errors pass through runtime helpers).
func panicLocation() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	inPanic := false
	for {
		f, more := frames.Next()
		switch {
		case f.Function == "runtime.gopanic":
			inPanic = true
		case inPanic && !strings.HasPrefix(f.Function, "runtime."):
			return f.Function + " " + filepath.Base(f.File) + ":" + strconv.Itoa(f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// logger returns s.Log, or the default logger when unset.
func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
