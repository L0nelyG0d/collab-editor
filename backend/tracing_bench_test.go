package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Overhead of tracing on one request through logRequests (#117):
//
//	go test -run '^$' -bench 'BenchmarkRequestTracing|BenchmarkTraceQueue' -benchmem
//
// The spans go through the production batch processor settings to an
// exporter that drops them, so the numbers are the request path's cost,
// not the network's.

func benchTracer(b *testing.B, ratio float64, exp sdktrace.SpanExporter) trace.Tracer {
	b.Helper()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(newSampler(ratio)),
		sdktrace.WithBatcher(exp,
			sdktrace.WithMaxQueueSize(traceQueueSize),
			sdktrace.WithMaxExportBatchSize(traceBatchSize),
			sdktrace.WithBatchTimeout(traceBatchTimeout)),
	)
	b.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		tp.Shutdown(ctx) //nolint:errcheck // a stuck exporter times out here
	})
	return tp.Tracer("bench")
}

func benchRequests(b *testing.B, tracer trace.Tracer) {
	srv := &Server{Log: newLogger(io.Discard), Tracer: tracer}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/documents/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := srv.logRequests(mux, mux)
	req := httptest.NewRequest("GET", "/api/documents/0b5e9a4c-62b1-4c1e-9f0e-2f1d3c4b5a69", nil)
	req.Header.Set("traceparent", "00-"+inTrace+"-"+inParent+"-01")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func BenchmarkRequestTracingOff(b *testing.B) { benchRequests(b, nil) }

func BenchmarkRequestTracingDefaultRatio(b *testing.B) {
	benchRequests(b, benchTracer(b, defaultTraceSampleRatio, tracetest.NewNoopExporter()))
}

func BenchmarkRequestTracingAllSampled(b *testing.B) {
	benchRequests(b, benchTracer(b, 1, tracetest.NewNoopExporter()))
}

// stuckExporter never finishes an export while its context lives, like an
// unreachable collector, so the batch queue fills up.
type stuckExporter struct{}

func (stuckExporter) ExportSpans(ctx context.Context, _ []sdktrace.ReadOnlySpan) error {
	<-ctx.Done()
	return ctx.Err()
}

func (stuckExporter) Shutdown(context.Context) error { return nil }

// BenchmarkTraceQueueMemory reports the heap held by a full span queue
// (traceQueueSize request spans with their attributes, plus the batch in
// the stuck export) while the collector does not answer: the bound on
// tracing's memory. Run it with -benchtime=1x.
func BenchmarkTraceQueueMemory(b *testing.B) {
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		tracer := benchTracer(b, 1, stuckExporter{})
		for range 2 * (traceQueueSize + traceBatchSize) {
			_, span := tracer.Start(context.Background(), "GET /api/documents/{id}", trace.WithSpanKind(trace.SpanKindServer))
			endServerSpan(span, "GET", "GET /api/documents/{id}", http.StatusOK)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc))/(1<<20), "MiB-full-queue") //nolint:gosec // heap sizes fit int64
	}
}
