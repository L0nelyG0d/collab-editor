package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Tracing (#117). Spans go to an in-memory exporter; the OTLP test at the
// end exports to a fake collector over HTTP.

var spanHex = regexp.MustCompile(`^[0-9a-f]{16}$`)

// memTracer returns a tracer that samples ratio of the new traces with the
// server's sampler and records every ended span synchronously.
func memTracer(t *testing.T, ratio float64) (trace.Tracer, *tracetest.InMemoryExporter) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(newSampler(ratio)), sdktrace.WithSyncer(exp))
	t.Cleanup(func() { tp.Shutdown(context.Background()) }) //nolint:errcheck // test cleanup
	return tp.Tracer("test"), exp
}

// tracedEnv is newLoggedEnv with tracing on: the server's spans and the DB
// spans of a pool that carries the tracer go to the returned exporter.
func tracedEnv(t *testing.T, ratio float64, withDB bool) (*testEnv, *logBuffer, *tracetest.InMemoryExporter) {
	t.Helper()
	tracer, exp := memTracer(t, ratio)
	db := closedDB(t)
	if withDB {
		testDB(t) // applies the schema
		cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.Tracer = newDBTracer(tracer)
		if db, err = pgxpool.NewWithConfig(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
	}
	logs := &logBuffer{}
	srv := NewServer(db, testSecret, false)
	clock := newFakeClock()
	srv.Now = clock.Now
	srv.Log = newLogger(logs)
	srv.Tracer = tracer
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.Shutdown)
	return &testEnv{t: t, srv: srv, ts: ts, clock: clock}, logs, exp
}

// serverSpans returns the ended server spans named name.
func serverSpans(exp *tracetest.InMemoryExporter, name string) []tracetest.SpanStub {
	var out []tracetest.SpanStub
	for _, s := range exp.GetSpans() {
		if s.SpanKind == trace.SpanKindServer && s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

func spanAttr(s tracetest.SpanStub, key string) (attribute.Value, bool) {
	for _, kv := range s.Attributes {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

// fakeEnv returns a getenv of the pairs kv.
func fakeEnv(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestTracingConfigOff(t *testing.T) {
	t.Parallel()
	env := fakeEnv
	const auth = "Basic SECRETMARK-dG9rZW4="
	c, err := tracingConfigFromEnv(env())
	if err != nil || c.Enabled {
		t.Fatalf("no variables: %+v, %v; want tracing off", c, err)
	}
	// Headers without an endpoint, or the SDK switched off: still off.
	for _, e := range []func(string) string{
		env("OTEL_EXPORTER_OTLP_HEADERS", "Authorization="+auth),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example/otlp", "OTEL_SDK_DISABLED", "true"),
	} {
		if c, err := tracingConfigFromEnv(e); err != nil || c.Enabled {
			t.Errorf("tracing on: %+v, %v", c, err)
		}
	}
}

func TestTracingConfigOn(t *testing.T) {
	t.Parallel()
	env := fakeEnv
	const auth = "Basic SECRETMARK-dG9rZW4="
	c, err := tracingConfigFromEnv(env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example/otlp/",
		"OTEL_EXPORTER_OTLP_HEADERS", "Authorization="+strings.ReplaceAll(auth, " ", "%20")+", X-Scope=a"))
	if err != nil || !c.Enabled {
		t.Fatalf("endpoint set: %+v, %v; want tracing on", c, err)
	}
	if c.Endpoint != "https://otlp.example/otlp/v1/traces" {
		t.Errorf("Endpoint = %q, want the base URL with /v1/traces", c.Endpoint)
	}
	if c.Headers["Authorization"] != auth || c.Headers["X-Scope"] != "a" || len(c.Headers) != 2 {
		t.Errorf("headers not parsed: %d entries", len(c.Headers))
	}
	if c.SampleRatio != defaultTraceSampleRatio || defaultTraceSampleRatio <= 0 || defaultTraceSampleRatio > 0.1 {
		t.Errorf("SampleRatio = %v, default %v; want a low default", c.SampleRatio, defaultTraceSampleRatio)
	}

	c, err = tracingConfigFromEnv(env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://base.example",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://traces.example/custom", "TRACE_SAMPLE_RATIO", "1"))
	if err != nil || c.Endpoint != "https://traces.example/custom" || c.SampleRatio != 1 {
		t.Errorf("traces endpoint and ratio: %+v, %v", c, err)
	}
}

func TestTracingConfigInvalid(t *testing.T) {
	t.Parallel()
	env := fakeEnv
	for _, e := range []func(string) string{
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example", "TRACE_SAMPLE_RATIO", "1.5"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example", "TRACE_SAMPLE_RATIO", "-0.1"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example", "TRACE_SAMPLE_RATIO", "SECRETMARK"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "ftp://SECRETMARK@otlp.example"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "SECRETMARK"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example", "OTEL_EXPORTER_OTLP_HEADERS", "SECRETMARK"),
		env("OTEL_EXPORTER_OTLP_ENDPOINT", "https://otlp.example", "OTEL_EXPORTER_OTLP_HEADERS", "Authorization=%zzSECRETMARK"),
	} {
		_, err := tracingConfigFromEnv(e)
		if err == nil {
			t.Errorf("invalid tracing variables accepted")
			continue
		}
		if strings.Contains(err.Error(), "SECRETMARK") {
			t.Errorf("error repeats the value: %v", err)
		}
	}
}

// With tracing off, a request carries no span, its log line no span_id,
// and startTracing builds nothing.
func TestTracingOffAddsNothing(t *testing.T) {
	t.Parallel()
	tr, err := startTracing(context.Background(), tracingConfig{}, newLogger(io.Discard))
	if err != nil || tr != nil {
		t.Fatalf("startTracing(off) = %v, %v; want nil", tr, err)
	}

	logs := &logBuffer{}
	srv := NewServer(closedDB(t), testSecret, false)
	srv.Log = newLogger(logs)
	mux := http.NewServeMux()
	var sawSpan atomic.Bool
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		sawSpan.Store(trace.SpanContextFromContext(r.Context()).IsValid())
	})
	ts := httptest.NewServer(srv.logRequests(mux, mux))
	defer ts.Close()
	rawGet(t, &testEnv{t: t, ts: ts}, "/probe", "traceparent", "00-"+inTrace+"-"+inParent+"-01")
	if sawSpan.Load() {
		t.Error("tracing off, but the handler's context carries a span")
	}
	rec := logs.wait(t, "http request", "GET /probe", 1)[0]
	if rec["trace_id"] != inTrace {
		t.Errorf("trace_id = %v, want the incoming %s", rec["trace_id"], inTrace)
	}
	if _, ok := rec["span_id"]; ok {
		t.Errorf("tracing off, but the record has a span_id: %v", rec)
	}
}

// An incoming traceparent is the parent of the server span, and the log
// line carries the same trace and span IDs. Its sampled flag cannot force
// sampling: the ratio decides.
func TestTracingHonoursTraceparent(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 1, false)
	rawGet(t, env, "/nowhere", "traceparent", "00-"+inTrace+"-"+inParent+"-01", "X-Request-ID", inRequestID)
	rec := logs.wait(t, "http request", unmatchedRoute, 1)[0]
	spans := serverSpans(exp, "GET")
	if len(spans) != 1 {
		t.Fatalf("%d server spans named GET, want 1: %+v", len(spans), exp.GetSpans())
	}
	s := spans[0]
	if s.SpanContext.TraceID().String() != inTrace || s.Parent.SpanID().String() != inParent || !s.Parent.IsRemote() {
		t.Errorf("span trace %s parent %s remote %v; want trace %s parent %s",
			s.SpanContext.TraceID(), s.Parent.SpanID(), s.Parent.IsRemote(), inTrace, inParent)
	}
	if rec["trace_id"] != inTrace || rec["span_id"] != s.SpanContext.SpanID().String() || rec["request_id"] != inRequestID {
		t.Errorf("log IDs %v; want trace %s span %s", rec, inTrace, s.SpanContext.SpanID())
	}
	if v, _ := spanAttr(s, "http.response.status_code"); v.AsInt64() != http.StatusNotFound {
		t.Errorf("status attribute %v, want 404", v.String())
	}
}

// A malformed traceparent starts a new trace; the log follows the span.
func TestTracingMalformedTraceparentStartsTrace(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 1, false)
	rawGet(t, env, "/nowhere/else", "traceparent", "00-garbage-SECRETMARK")
	rec := logs.wait(t, "http request", unmatchedRoute, 1)[0]
	spans := serverSpans(exp, "GET")
	if len(spans) != 1 || spans[0].Parent.IsValid() {
		t.Fatalf("malformed traceparent: spans %+v", spans)
	}
	if rec["trace_id"] != spans[0].SpanContext.TraceID().String() || rec["span_id"] != spans[0].SpanContext.SpanID().String() {
		t.Errorf("log IDs %v differ from the span's", rec)
	}
	if strings.Contains(logs.String(), "SECRETMARK") {
		t.Error("header value echoed into logs")
	}
}

// Ratio 0: a client's sampled flag exports nothing; the IDs still log.
func TestTracingSampledFlagCannotForceSampling(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 0, false)
	rawGet(t, env, "/nowhere", "traceparent", "00-"+inTrace+"-"+inParent+"-01")
	rec := logs.wait(t, "http request", unmatchedRoute, 1)[0]
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("ratio 0 exported %d spans for a sampled traceparent", n)
	}
	if rec["trace_id"] != inTrace || !spanHex.MatchString(rec["span_id"].(string)) {
		t.Errorf("unsampled request IDs: %v", rec)
	}
}

// #352: the client also picks the trace ID of its traceparent. A sampler
// that decides by trace ID keeps every request whose ID ends low, at any
// ratio above 0. Such requests must be kept no more often than others.
func TestTracingChosenTraceIDCannotForceSampling(t *testing.T) {
	t.Parallel()
	const n, ratio = 400, 0.05
	env, logs, exp := tracedEnv(t, ratio, false)
	for i := range n {
		id := fmt.Sprintf("%016x0000000000000001", uint64(i+1)<<8)
		rawGet(t, env, "/nowhere", "traceparent", "00-"+id+"-"+inParent+"-01")
	}
	logs.wait(t, "http request", unmatchedRoute, n)
	// About 20 are expected; 60 is more than 9 standard deviations above.
	if kept := len(serverSpans(exp, "GET")); float64(kept) > 3*n*ratio {
		t.Errorf("ratio %.2f kept %d of %d requests with a chosen low trace ID, want about %.0f",
			ratio, kept, n, n*ratio)
	}
}

// #352: the client's tracestate (up to 32 members of 256 bytes, about
// 8 KB) is not copied onto the exported span.
func TestTracingDropsIncomingTracestate(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 1, false)
	members := make([]string, 32)
	for i := range members {
		members[i] = fmt.Sprintf("k%02d=%s", i, strings.Repeat("A", 250))
	}
	rawGet(t, env, "/nowhere", "traceparent", "00-"+inTrace+"-"+inParent+"-01",
		"tracestate", strings.Join(members, ","))
	logs.wait(t, "http request", unmatchedRoute, 1)
	spans := serverSpans(exp, "GET")
	if len(spans) != 1 {
		t.Fatalf("%d server spans, want 1: %+v", len(spans), exp.GetSpans())
	}
	if ts := spans[0].SpanContext.TraceState(); ts.Len() != 0 {
		t.Errorf("the server span carries the client's tracestate: %d members, %d bytes", ts.Len(), len(ts.String()))
	}
}

// A remote parent that is not sampled is followed (it can only lower the
// volume, and keeps the app from exporting a trace Traefik dropped); the
// log still carries the incoming trace ID.
func TestTracingFollowsUnsampledParent(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 1, false)
	rawGet(t, env, "/nowhere", "traceparent", "00-"+inTrace+"-"+inParent+"-00")
	rec := logs.wait(t, "http request", unmatchedRoute, 1)[0]
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("ratio 1 exported %d spans for an unsampled parent", n)
	}
	if rec["trace_id"] != inTrace {
		t.Errorf("log trace_id %v, want the incoming %s", rec["trace_id"], inTrace)
	}
}

// requestSampler (#352): a remote sampled parent with a low trace ID, or no
// parent, is kept at about ratio by the random draw; a local parent is
// followed either way.
func TestRequestSamplerDecision(t *testing.T) {
	t.Parallel()
	const n, ratio = 10000, 0.05
	s := newSampler(ratio)
	low, err := trace.TraceIDFromHex("0123456789abcdef0000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	remote := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: low, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, Remote: true,
	})
	for name, ctx := range map[string]context.Context{
		"remote sampled parent, low trace ID": trace.ContextWithRemoteSpanContext(context.Background(), remote),
		"no parent":                           context.Background(),
	} {
		kept := 0
		for range n {
			if s.ShouldSample(sdktrace.SamplingParameters{ParentContext: ctx, TraceID: low}).Decision == sdktrace.RecordAndSample {
				kept++
			}
		}
		// About 500 are expected; the bounds are more than 9 standard deviations away.
		if kept < 300 || kept > 700 {
			t.Errorf("%s: kept %d of %d at ratio %.2f", name, kept, n, ratio)
		}
	}
	for _, flags := range []trace.TraceFlags{0, trace.FlagsSampled} {
		local := remote.WithRemote(false).WithTraceFlags(flags)
		ctx := trace.ContextWithSpanContext(context.Background(), local)
		res := s.ShouldSample(sdktrace.SamplingParameters{ParentContext: ctx, TraceID: low})
		if want := flags.IsSampled(); (res.Decision == sdktrace.RecordAndSample) != want {
			t.Errorf("local parent sampled=%v: decision %v", want, res.Decision)
		}
		if res.Tracestate.Len() != 0 {
			t.Errorf("the decision carries a tracestate: %q", res.Tracestate.String())
		}
	}
}

// One HTTP request: a server span with database child spans, and its log
// line carries the same trace_id and span_id. Queries outside a request
// (background work) get no spans; query arguments are not recorded.
func TestTracingRequestHasDBChildSpans(t *testing.T) {
	t.Parallel()
	env, logs, exp := tracedEnv(t, 1, true)
	c := env.client()
	name := uniqueName(t)
	cleanupUser(t, name)
	const password = "Pa55word-FIXTURE-secret"
	c.expect("POST", "/api/register", map[string]string{"username": name, "password": password}, http.StatusCreated)
	const title = "Quarterly CONTENT-FIXTURE plan"
	c.expect("POST", "/api/documents", map[string]string{"title": title}, http.StatusCreated)
	exp.Reset()
	c.do("GET", "/api/documents", nil, "traceparent", "00-"+inTrace+"-"+inParent+"-01",
		"tracestate", "vendor=CLIENT-STATE")

	rec := logs.wait(t, "http request", "GET /api/documents", 1)[0]
	spans := serverSpans(exp, "GET /api/documents")
	if len(spans) != 1 {
		t.Fatalf("%d server spans GET /api/documents, want 1: %+v", len(spans), exp.GetSpans())
	}
	srv := spans[0]
	if rec["trace_id"] != srv.SpanContext.TraceID().String() || rec["span_id"] != srv.SpanContext.SpanID().String() {
		t.Errorf("log IDs %v, span trace %s span %s", rec, srv.SpanContext.TraceID(), srv.SpanContext.SpanID())
	}
	if srv.SpanContext.TraceID().String() != inTrace {
		t.Errorf("trace %s, want the proxy's %s", srv.SpanContext.TraceID(), inTrace)
	}
	if v, _ := spanAttr(srv, "http.route"); v.AsString() != "/api/documents" {
		t.Errorf("http.route = %q", v.AsString())
	}
	checkDBChildren(t, exp.GetSpans(), srv)
	checkNoSecretAttrs(t, exp.GetSpans(), name, password, "CONTENT-FIXTURE", c.cookie())
	for _, s := range exp.GetSpans() {
		if ts := s.SpanContext.TraceState(); ts.Len() != 0 {
			t.Errorf("span %q carries the client's tracestate %q (#352)", s.Name, ts.String())
		}
	}

	exp.Reset()
	if _, err := env.srv.DB.Exec(context.Background(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("a query outside a request made %d spans", n)
	}
}

// checkDBChildren checks that spans hold database spans and that each is a
// client child of the server span srv with an operation name.
func checkDBChildren(t *testing.T, spans []tracetest.SpanStub, srv tracetest.SpanStub) {
	t.Helper()
	n := 0
	for _, s := range spans {
		if v, _ := spanAttr(s, "db.system.name"); v.AsString() != "postgresql" {
			continue
		}
		n++
		if s.SpanKind != trace.SpanKindClient || s.Parent.SpanID() != srv.SpanContext.SpanID() ||
			s.SpanContext.TraceID() != srv.SpanContext.TraceID() {
			t.Errorf("database span %q is not a client child of the server span: %+v", s.Name, s)
		}
		if v, _ := spanAttr(s, "db.operation.name"); v.AsString() == "" {
			t.Errorf("database span %q has no operation", s.Name)
		}
	}
	if n == 0 {
		t.Fatalf("no database spans: %+v", spans)
	}
}

// checkNoSecretAttrs fails if an attribute of spans contains a secret.
func checkNoSecretAttrs(t *testing.T, spans []tracetest.SpanStub, secrets ...string) {
	t.Helper()
	for _, s := range spans {
		for _, kv := range s.Attributes {
			for _, secret := range secrets {
				if strings.Contains(kv.Value.String(), secret) {
					t.Errorf("span %q attribute %s holds %q", s.Name, kv.Key, secret)
				}
			}
		}
	}
}

// The sync socket gets one span for the handshake, ended at the upgrade,
// and none for its messages.
func TestTracingWebSocketHandshakeOnly(t *testing.T) {
	t.Parallel()
	env, _, exp := tracedEnv(t, 1, true)
	c := env.client()
	name := uniqueName(t)
	cleanupUser(t, name)
	c.expect("POST", "/api/register", map[string]string{"username": name, "password": "Pa55word-FIXTURE-secret"}, http.StatusCreated)
	docID := c.expect("POST", "/api/documents", map[string]string{"title": "t"}, http.StatusCreated).Body["id"].(string)
	exp.Reset()

	ws, res, err := env.dial(c, docID)
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, res)
	}
	ws.readSync()
	route := "GET /api/documents/{id}/ws"
	spans := serverSpans(exp, route)
	if len(spans) != 1 {
		t.Fatalf("%d handshake spans while the socket is open, want 1 ended at the upgrade: %+v", len(spans), exp.GetSpans())
	}
	if v, _ := spanAttr(spans[0], "http.response.status_code"); v.AsInt64() != http.StatusSwitchingProtocols {
		t.Errorf("handshake status %v, want 101", v.String())
	}
	before := len(exp.GetSpans())
	for i := uint32(1); i <= 3; i++ {
		ws.send(updateFrame(i, "SYNC-FIXTURE"))
		ws.expectAck(i)
	}
	if after := len(exp.GetSpans()); after != before {
		t.Errorf("sync messages made %d spans", after-before)
	}
	ws.conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck // only the spans matter
}

// fakeCollector is an OTLP/HTTP endpoint that answers status and records
// the requests' paths and Authorization headers; its error body repeats
// the header, as a careless backend might.
type fakeCollector struct {
	mu     sync.Mutex
	status int
	paths  []string
	auths  []string
}

func (f *fakeCollector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body) //nolint:errcheck // the body is not checked
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	status := f.status
	f.mu.Unlock()
	if status != http.StatusOK {
		http.Error(w, "denied for "+r.Header.Get("Authorization"), status)
	}
}

// The real exporter sends to the configured endpoint with the configured
// headers; a failed export is logged as one JSON line without the token.
func TestTracingExportKeepsSecretsOutOfLogs(t *testing.T) {
	t.Parallel()
	col := &fakeCollector{status: http.StatusUnauthorized}
	ts := httptest.NewServer(col)
	defer ts.Close()
	token := base64.StdEncoding.EncodeToString([]byte("123456:glc_SECRETMARK"))
	cfg, err := tracingConfigFromEnv(func(k string) string {
		return map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": ts.URL + "/otlp",
			"OTEL_EXPORTER_OTLP_HEADERS":  "Authorization=Basic%20" + token,
			"TRACE_SAMPLE_RATIO":          "1",
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	tr, err := startTracing(context.Background(), cfg, newLogger(logs))
	if err != nil || tr == nil {
		t.Fatalf("startTracing = %v, %v", tr, err)
	}
	_, span := tr.tracer.Start(context.Background(), "probe")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tr.provider.ForceFlush(ctx) //nolint:errcheck // the export error is logged, checked below
	logs.wait(t, "trace export failed", "", 1)
	if err := tr.shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}

	col.mu.Lock()
	paths, auths := col.paths, col.auths
	col.mu.Unlock()
	if len(paths) == 0 || paths[0] != "/otlp/v1/traces" || auths[0] != "Basic "+token {
		t.Errorf("collector saw paths %v; Authorization sent as configured: %v", paths, len(auths) > 0 && auths[0] == "Basic "+token)
	}
	rec := logs.find(t, "trace export failed", "")[0]
	if rec["reason"] != "HTTP 401" {
		t.Errorf("reason = %v, want HTTP 401", rec["reason"])
	}
	if len(logs.find(t, "tracing enabled", "")) != 1 {
		t.Errorf("no startup record: %s", logs.String())
	}
	for _, secret := range []string{token, "SECRETMARK", "glc_"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q:\n%s", secret, logs.String())
		}
	}
}
