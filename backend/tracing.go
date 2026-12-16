package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Tracing (#117): not implemented yet; these declarations let the tests of
// #117 compile and fail at their assertions.

const defaultTraceSampleRatio = 0.05

type tracingConfig struct {
	Enabled     bool
	Endpoint    string
	Headers     map[string]string
	SampleRatio float64
}

func tracingConfigFromEnv(func(string) string) (tracingConfig, error) {
	return tracingConfig{SampleRatio: defaultTraceSampleRatio}, nil
}

func newSampler(float64) sdktrace.Sampler { return sdktrace.AlwaysSample() }

type tracing struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
}

func startTracing(context.Context, tracingConfig, *slog.Logger) (*tracing, error) { return nil, nil }

func (t *tracing) shutdown(ctx context.Context) error { return t.provider.Shutdown(ctx) }

type dbTracer struct{}

func newDBTracer(trace.Tracer) pgx.QueryTracer { return dbTracer{} }

func (dbTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (dbTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
