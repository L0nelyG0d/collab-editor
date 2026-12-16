package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultSyncStatsInterval = 15 * time.Second

func syncStatsIntervalFromEnv(getenv func(string) string) (time.Duration, error) {
	v := getenv("SYNC_STATS_INTERVAL")
	if v == "" {
		return defaultSyncStatsInterval, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("SYNC_STATS_INTERVAL must be a positive duration such as 15s")
	}
	return d, nil
}

// syncStatsLoop emits aggregate state only. ticks is injectable for tests.
func syncStatsLoop(ctx context.Context, ticks <-chan time.Time, h *hub, db *pgxpool.Pool, logger *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			emitSyncStats(h, db, logger)
		}
	}
}

func emitSyncStats(h *hub, db *pgxpool.Pool, logger *slog.Logger) {
	h.mu.Lock()
	rooms := int64(len(h.rooms))
	h.mu.Unlock()
	attrs := []any{
		slog.Int64("open_sockets", h.stats.open.Load()),
		slog.Int64("joined_sockets", h.stats.joined.Load()),
		slog.Int64("rooms", rooms),
		slog.Int64("joins_in_progress", h.stats.joining.Load()),
		slog.Uint64("frames_in", h.stats.framesIn.Swap(0)),
		slog.Uint64("frames_out", h.stats.framesOut.Swap(0)),
		slog.Int64("queued_bytes", h.stats.queued.Load()),
	}
	if f, ok := h.fan.(*pgFanout); ok {
		attrs = append(attrs, fanoutStatsAttrs(h, f)...)
	}
	if db != nil {
		p := db.Stat()
		attrs = append(attrs,
			slog.Int("pool_acquired", int(p.AcquiredConns())),
			slog.Int("pool_idle", int(p.IdleConns())),
			slog.Int("pool_max", int(p.MaxConns())),
			slog.Int64("pool_acquire_count", p.AcquireCount()),
			slog.Int64("pool_empty_acquire_count", p.EmptyAcquireCount()),
			slog.Duration("pool_acquire_wait", p.EmptyAcquireWaitTime()),
		)
	}
	logger.Info("sync_stats", attrs...)
}

func startSyncStats(ctx context.Context, h *hub, db *pgxpool.Pool, logger *slog.Logger) {
	interval, err := syncStatsIntervalFromEnv(os.Getenv)
	if err != nil {
		logger.Error("sync_stats configuration", slog.String("error", err.Error()))
		return
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		syncStatsLoop(ctx, ticker.C, h, db, logger)
	}()
}

// fanoutStatsAttrs: the fan-out counters since the last record (#184).
func fanoutStatsAttrs(h *hub, f *pgFanout) []any {
	return []any{
		slog.Uint64("fanout_published", f.stats.published.Swap(0)),
		slog.Uint64("fanout_notifies", f.stats.notifies.Swap(0)),
		slog.Uint64("fanout_flush_errors", f.stats.flushErrors.Swap(0)),
		slog.Duration("fanout_flush_max", time.Duration(f.stats.flushMaxMicros.Swap(0))*time.Microsecond),
		slog.Uint64("fanout_received", f.stats.received.Swap(0)),
		slog.Uint64("fanout_dropped", f.stats.dropped.Swap(0)),
		slog.Uint64("fanout_rejected", f.stats.rejected.Swap(0)),
		slog.Uint64("fanout_reconnects", f.stats.reconnects.Swap(0)),
		slog.Bool("fanout_listening", f.listenPID.Load() != 0),
		slog.Float64("fanout_queue_usage", math.Float64frombits(f.stats.queueUsage.Load())),
		slog.Uint64("remote_rows", h.stats.remoteRows.Swap(0)),
		slog.Uint64("catch_ups", h.stats.catchUps.Swap(0)),
		slog.Uint64("remote_overflows", h.stats.remoteOverflows.Swap(0)),
		slog.Int64("remote_queued_bytes", h.stats.remoteQueued.Load()),
		slog.Uint64("role_checks", h.stats.roleChecks.Swap(0)),
	}
}
