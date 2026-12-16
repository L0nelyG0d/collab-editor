package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Tracing (#117): OpenTelemetry spans for the HTTP requests and the
// database queries they make, sent over OTLP/HTTP (Grafana Cloud Tempo).
//
// Off unless OTEL_EXPORTER_OTLP_TRACES_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT
// is set (and OTEL_SDK_DISABLED is not "true"). Off, no span, exporter or
// pgx tracer exists and the request path only tests Server.Tracer for nil.
//
//	OTEL_EXPORTER_OTLP_ENDPOINT         base URL; /v1/traces is appended
//	OTEL_EXPORTER_OTLP_TRACES_ENDPOINT  full traces URL, used as is (wins)
//	OTEL_EXPORTER_OTLP_HEADERS          key=value,... (values URL-encoded),
//	                                    e.g. Authorization=Basic%20<base64>;
//	                                    OTEL_EXPORTER_OTLP_TRACES_HEADERS wins
//	TRACE_SAMPLE_RATIO                  share of traces kept, 0 to 1
//	                                    (default defaultTraceSampleRatio)
//	OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES  the usual resource settings
//
// Header values and the endpoint are never logged; configuration errors
// name the variable, not its value.
//
// Sampling (#352): an incoming traceparent comes from the client, also
// through Traefik, which passes it on. So nothing in it can raise sampling:
// each request is kept by the app's own random draw at TRACE_SAMPLE_RATIO,
// never by the trace ID or the sampled flag the caller sent. Only its
// sampled=false is followed, which can only lower the volume and keeps the
// app from exporting a trace that Traefik dropped. The trace ID and parent
// span ID are continued, so a kept request stays in the proxy's trace. The
// incoming tracestate is dropped and baggage is never read, so no caller
// text reaches a span. See _docs/alerts.md "Traces".
// Spans queue in a bounded batch processor (traceQueueSize spans); when it
// is full, new spans are dropped rather than held.

const (
	defaultTraceSampleRatio = 0.05
	defaultServiceName      = "collab-editor"
	tracerName              = "github.com/L0nelyG0d/collab-editor/backend"

	traceQueueSize      = 2048
	traceBatchSize      = 512
	traceBatchTimeout   = 5 * time.Second
	traceExportTimeout  = 10 * time.Second
	traceRetryMaxTime   = 30 * time.Second
	traceErrorLogPeriod = time.Minute
	dbQueryTextMax      = 1024
)

// tracingConfig is the tracing part of the configuration.
type tracingConfig struct {
	Enabled     bool
	Endpoint    string            // full traces URL
	Headers     map[string]string // secret: never logged
	SampleRatio float64
}

// tracingConfigFromEnv reads the variables above. Errors name the variable,
// never its value (a header value is a credential).
func tracingConfigFromEnv(getenv func(string) string) (tracingConfig, error) {
	c := tracingConfig{SampleRatio: defaultTraceSampleRatio}
	if v := getenv("TRACE_SAMPLE_RATIO"); v != "" {
		r, err := strconv.ParseFloat(v, 64)
		if err != nil || r < 0 || r > 1 {
			return c, errors.New("TRACE_SAMPLE_RATIO must be a number from 0 to 1")
		}
		c.SampleRatio = r
	}
	endpointVar, endpoint := otlpTracesEndpoint(getenv)
	if endpoint == "" || strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") {
		return c, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return c, fmt.Errorf("%s must be an http or https URL without user info", endpointVar)
	}
	headersVar, headers := "OTEL_EXPORTER_OTLP_TRACES_HEADERS", getenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS")
	if headers == "" {
		headersVar, headers = "OTEL_EXPORTER_OTLP_HEADERS", getenv("OTEL_EXPORTER_OTLP_HEADERS")
	}
	if c.Headers, err = parseOTLPHeaders(headers); err != nil {
		return c, fmt.Errorf("%s: %w", headersVar, err)
	}
	c.Enabled, c.Endpoint = true, endpoint
	return c, nil
}

// otlpTracesEndpoint returns the variable that sets the traces URL and the
// URL: OTEL_EXPORTER_OTLP_TRACES_ENDPOINT as is, else
// OTEL_EXPORTER_OTLP_ENDPOINT with /v1/traces appended, else "".
func otlpTracesEndpoint(getenv func(string) string) (string, string) {
	if v := getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); v != "" {
		return "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", v
	}
	if v := getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); v != "" {
		return "OTEL_EXPORTER_OTLP_ENDPOINT", strings.TrimRight(v, "/") + "/v1/traces"
	}
	return "", ""
}

// headerNameRe is an HTTP header name (RFC 9110 token).
var headerNameRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// parseOTLPHeaders parses key=value pairs separated by commas, values
// URL-encoded, as the OpenTelemetry specification defines them.
func parseOTLPHeaders(s string) (map[string]string, error) {
	h := map[string]string{}
	if strings.TrimSpace(s) == "" {
		return h, nil
	}
	for i, pair := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || !headerNameRe.MatchString(k) {
			return nil, fmt.Errorf("entry %d is not name=value", i+1)
		}
		val, err := url.PathUnescape(strings.TrimSpace(v))
		if err != nil {
			return nil, fmt.Errorf("entry %d has a malformed URL-encoded value", i+1)
		}
		h[k] = val
	}
	return h, nil
}

// newSampler returns the sampler of the server's spans (requestSampler).
func newSampler(ratio float64) sdktrace.Sampler { return requestSampler{ratio: ratio} }

// requestSampler keeps a request with probability ratio, drawn at random
// for each request, so a caller cannot pick a trace ID that is always kept
// (#352). A span with a local parent (a database span) follows that parent;
// a remote parent that is not sampled is followed too (it can only drop).
// The result never carries a tracestate, so a caller's is never exported.
type requestSampler struct{ ratio float64 }

func (s requestSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	psc := trace.SpanContextFromContext(p.ParentContext)
	var keep bool
	switch {
	case psc.IsValid() && (!psc.IsRemote() || !psc.IsSampled()):
		keep = psc.IsSampled()
	default:
		keep = rand.Float64() < s.ratio // [0, 1): ratio 0 keeps none, 1 keeps all
	}
	if keep {
		return sdktrace.SamplingResult{Decision: sdktrace.RecordAndSample}
	}
	return sdktrace.SamplingResult{Decision: sdktrace.Drop}
}

func (s requestSampler) Description() string {
	return fmt.Sprintf("RequestRandomRatio{%g}", s.ratio)
}

// tracing is the running tracer provider.
type tracing struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
}

// startTracing starts the OTLP exporter for cfg; nil when tracing is off.
func startTracing(ctx context.Context, cfg tracingConfig, log *slog.Logger) (*tracing, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	exp, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(cfg.Endpoint),
		otlptracehttp.WithHeaders(cfg.Headers),
		otlptracehttp.WithCompression(otlptracehttp.GzipCompression),
		otlptracehttp.WithTimeout(traceExportTimeout),
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{
			Enabled: true, InitialInterval: time.Second, MaxInterval: 5 * time.Second, MaxElapsedTime: traceRetryMaxTime,
		}),
	)
	if err != nil {
		return nil, errors.New("tracing: the OTLP exporter could not be configured")
	}
	res, err := resource.Merge(
		resource.NewSchemaless(attribute.String("service.name", defaultServiceName)),
		// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES; malformed ones are skipped.
		envResource(ctx),
	)
	if err != nil {
		res = resource.NewSchemaless(attribute.String("service.name", defaultServiceName))
	}
	limits := sdktrace.NewSpanLimits()
	limits.AttributeCountLimit = 32
	limits.EventCountLimit = 8
	limits.LinkCountLimit = 4
	limits.AttributeValueLengthLimit = 2 * dbQueryTextMax
	report := &exportReporter{log: log}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(newSampler(cfg.SampleRatio)),
		sdktrace.WithResource(res),
		sdktrace.WithRawSpanLimits(limits),
		sdktrace.WithBatcher(&reportingExporter{SpanExporter: exp, report: report},
			sdktrace.WithMaxQueueSize(traceQueueSize),
			sdktrace.WithMaxExportBatchSize(traceBatchSize),
			sdktrace.WithBatchTimeout(traceBatchTimeout),
			sdktrace.WithExportTimeout(traceExportTimeout+traceRetryMaxTime),
		),
	)
	// Errors the SDK reports itself (instead of the default plain-text line
	// on stderr): one JSON line, summarized like an export error.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(report.report))
	log.Info("tracing enabled", slog.Float64("sample_ratio", cfg.SampleRatio))
	return &tracing{provider: tp, tracer: tp.Tracer(tracerName)}, nil
}

// envResource returns the resource of the OTEL_* resource variables.
func envResource(ctx context.Context) *resource.Resource {
	r, err := resource.New(ctx, resource.WithFromEnv())
	if err != nil && r == nil {
		return resource.Empty()
	}
	return r
}

// shutdown exports the queued spans and stops the exporter.
func (t *tracing) shutdown(ctx context.Context) error {
	return t.provider.Shutdown(ctx)
}

// reportingExporter logs a failed export (exportReporter) and reports
// success to the batch processor, which would otherwise hand the raw error,
// which can quote the collector's answer, to otel's global handler.
type reportingExporter struct {
	sdktrace.SpanExporter
	report *exportReporter
}

func (e *reportingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.report.report(err)
	}
	return nil
}

// exportReporter writes "trace export failed" at most once per
// traceErrorLogPeriod, with the failures suppressed since the last line.
type exportReporter struct {
	log        *slog.Logger
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

func (r *exportReporter) report(err error) {
	r.mu.Lock()
	now := time.Now()
	if !r.last.IsZero() && now.Sub(r.last) < traceErrorLogPeriod {
		r.suppressed++
		r.mu.Unlock()
		return
	}
	n := r.suppressed
	r.last, r.suppressed = now, 0
	r.mu.Unlock()
	r.log.Warn("trace export failed",
		slog.String("reason", exportErrorSummary(err)),
		slog.Int("suppressed", n))
}

// otlpStatusRe finds the status of a refused export ("failed to send to
// <url>: 401 Unauthorized (body: ...)").
var otlpStatusRe = regexp.MustCompile(`failed to send to \S+: ([1-5][0-9]{2})\b`)

// exportErrorSummary names the kind of a tracing error without its text,
// which can hold the endpoint, the collector's answer or a header.
func exportErrorSummary(err error) string {
	var ue *url.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if m := otlpStatusRe.FindStringSubmatch(err.Error()); m != nil {
		return "HTTP " + m[1]
	}
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "timeout"
		}
		return "connection failed"
	}
	return "error"
}

// traceContext reads and writes the W3C traceparent header.
var traceContext propagation.TraceContext

// startServerSpan starts the server span of r, a child of a valid incoming
// traceparent, and puts its trace and span IDs on the request log. The
// incoming tracestate is dropped (#352); requestSampler decides sampling.
func (s *Server) startServerSpan(ctx context.Context, r *http.Request, rl *requestLog) (context.Context, trace.Span) {
	ctx = traceContext.Extract(ctx, propagation.HeaderCarrier(r.Header))
	if in := trace.SpanContextFromContext(ctx); in.IsValid() {
		ctx = trace.ContextWithRemoteSpanContext(ctx, in.WithTraceState(trace.TraceState{}))
	}
	method := logMethod(r.Method)
	ctx, span := s.Tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("http.request.method", method)))
	sc := span.SpanContext()
	rl.traceID, rl.spanID = sc.TraceID().String(), sc.SpanID().String()
	return ctx, span
}

// endServerSpan names the span "METHOD /route" and ends it with status.
// Only the route pattern is recorded, never the path with its IDs.
func endServerSpan(span trace.Span, method, route string, status int) {
	method = logMethod(method)
	if route != unmatchedRoute {
		path := route
		if _, p, ok := strings.Cut(route, " "); ok {
			path = p
		}
		span.SetName(method + " " + path)
		span.SetAttributes(attribute.String("http.route", path))
	}
	span.SetAttributes(attribute.Int("http.response.status_code", status))
	if status >= 500 {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// dbTracer makes a client span for each database query run inside a
// sampled request. Queries outside one (background loops, sync messages on
// the room goroutine) get none, so their cost is one context lookup.
type dbTracer struct{ tracer trace.Tracer }

type dbSpanKey struct{}

// newDBTracer returns the pgx tracer of the pool when tracing is on.
func newDBTracer(t trace.Tracer) pgx.QueryTracer { return dbTracer{tracer: t} }

func (t dbTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !trace.SpanFromContext(ctx).IsRecording() {
		return ctx
	}
	op := sqlOperation(data.SQL)
	ctx, span := t.tracer.Start(ctx, op, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("db.system.name", "postgresql"),
		attribute.String("db.operation.name", op),
		// The statement only: arguments are never recorded.
		attribute.String("db.query.text", queryText(data.SQL)),
	))
	return context.WithValue(ctx, dbSpanKey{}, span)
}

func (dbTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span, ok := ctx.Value(dbSpanKey{}).(trace.Span)
	if !ok {
		return
	}
	if data.Err != nil {
		reason := dbErrorSummary(data.Err)
		span.SetAttributes(attribute.String("error.type", reason))
		span.SetStatus(codes.Error, reason)
	}
	span.End()
}

// dbErrorSummary is the SQLSTATE or the kind of a query error, never its
// message, which can quote a value ("invalid input syntax ... \"x\"").
func dbErrorSummary(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr):
		return pgErr.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "error"
}

// sqlOperation is the first keyword of a statement, upper case.
func sqlOperation(sql string) string {
	sql = strings.TrimSpace(sql)
	end := strings.IndexFunc(sql, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
	if end < 0 {
		end = len(sql)
	}
	if end == 0 {
		return "QUERY"
	}
	return strings.ToUpper(sql[:end])
}

var (
	sqlStringRe = regexp.MustCompile(`'(?:[^']|'')*'`)
	sqlSpaceRe  = regexp.MustCompile(`\s+`)
)

// queryText is the statement with string literals replaced by '?' and
// whitespace collapsed, at most dbQueryTextMax bytes. The statements are
// constants with $n placeholders; the literal rule is a second guard.
func queryText(sql string) string {
	s := sqlSpaceRe.ReplaceAllString(sqlStringRe.ReplaceAllString(sql, "'?'"), " ")
	s = strings.TrimSpace(s)
	if len(s) > dbQueryTextMax {
		s = strings.ToValidUTF8(s[:dbQueryTextMax], "")
	}
	return s
}
