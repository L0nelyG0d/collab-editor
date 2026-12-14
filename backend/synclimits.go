package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

// Sync memory limits of one pod (#182). A pod that drains sends its clients
// to the other pods within about a second; without these limits every one
// of them queues its whole opening state at once and the pod runs out of
// memory. The defaults fit the 256Mi pod (README, "Sync memory").
type syncLimits struct {
	// MaxJoins bounds the joins in progress: from loading the opening state
	// until its SYNC_DONE is written to the socket (SYNC_MAX_JOINS).
	MaxJoins int
	// MaxJoinBytes bounds the opening-state bytes queued and not yet written,
	// over all joins in progress (SYNC_MAX_JOIN_MB). A join larger than all
	// of it waits until it can run alone.
	MaxJoinBytes int64
	// MaxQueued bounds the live frames queued for one client; a client
	// further behind is dropped and resyncs on reconnect (SYNC_MAX_QUEUED_MB).
	MaxQueued int
	// CloseWindow spreads the closes at shutdown (SYNC_CLOSE_WINDOW).
	CloseWindow time.Duration
}

var defaultSyncLimits = syncLimits{
	MaxJoins:     32,
	MaxJoinBytes: 64 << 20,
	// Eight of the largest live frames.
	MaxQueued:   8 * maxFrame,
	CloseWindow: 5 * time.Second,
}

// maxCloseWindow keeps the shutdown inside the pod's 30 s grace period with
// a margin (see shutdownTimeout).
const maxCloseWindow = 20 * time.Second

// syncLimitsFromEnv overrides defaultSyncLimits with the SYNC_* variables.
// Every error names its variable.
func syncLimitsFromEnv(getenv func(string) string) (syncLimits, error) {
	l := defaultSyncLimits
	joinMB, queuedMB := int(l.MaxJoinBytes>>20), l.MaxQueued>>20
	for _, v := range []struct {
		name     string
		min, max int
		dst      *int
	}{
		{"SYNC_MAX_JOINS", 1, 10_000, &l.MaxJoins},
		{"SYNC_MAX_JOIN_MB", 1, 4096, &joinMB},
		// One live frame must fit.
		{"SYNC_MAX_QUEUED_MB", 2, 1024, &queuedMB},
	} {
		s := getenv(v.name)
		if s == "" {
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil || n < v.min || n > v.max {
			return l, fmt.Errorf("%s must be a whole number from %d to %d", v.name, v.min, v.max)
		}
		*v.dst = n
	}
	l.MaxJoinBytes, l.MaxQueued = int64(joinMB)<<20, queuedMB<<20
	if s := getenv("SYNC_CLOSE_WINDOW"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 || d > maxCloseWindow {
			return l, fmt.Errorf("SYNC_CLOSE_WINDOW must be a duration from 0s to %s, such as 5s", maxCloseWindow)
		}
		l.CloseWindow = d
	}
	return l, nil
}

// shutdownTimeout is how long run waits for the HTTP server and the
// staggered closes together: the close window and 5 s for the last close
// handshakes, at least 10 s.
func shutdownTimeout(closeWindow time.Duration) time.Duration {
	return max(10*time.Second, closeWindow+5*time.Second)
}

// joinGate admits joins: at most MaxJoins at a time and at most MaxJoinBytes
// of opening state queued. Waiters are served in arrival order.
type joinGate struct {
	slots    *semaphore.Weighted
	bytes    *semaphore.Weighted
	maxBytes int64
}

func newJoinGate(l syncLimits) *joinGate {
	return &joinGate{
		slots:    semaphore.NewWeighted(int64(l.MaxJoins)),
		bytes:    semaphore.NewWeighted(l.MaxJoinBytes),
		maxBytes: l.MaxJoinBytes,
	}
}

// joinTicket is one admitted join; release returns its slot and bytes, once.
type joinTicket struct {
	gate  *joinGate
	bytes int64
	once  sync.Once
}

// admit waits for a slot, then for size bytes (capped at the whole budget,
// so a larger join still runs, alone). size is read by estimate once the
// slot is held, so at most MaxJoins estimates run at a time. It returns
// ctx's error when ctx ends first.
func (g *joinGate) admit(ctx context.Context, estimate func() int64) (*joinTicket, error) {
	if err := g.slots.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	size := min(max(estimate(), 1), g.maxBytes)
	if err := g.bytes.Acquire(ctx, size); err != nil {
		g.slots.Release(1)
		return nil, err
	}
	return &joinTicket{gate: g, bytes: size}, nil
}

func (t *joinTicket) release() {
	t.once.Do(func() {
		t.gate.bytes.Release(t.bytes)
		t.gate.slots.Release(1)
	})
}

// joinSizeSQL estimates the bytes of the opening state of document $1: the
// snapshot and the log after it, with each frame's 9-byte header.
// octet_length reads a stored value's length without decompressing it.
const joinSizeSQL = `SELECT COALESCE(octet_length(d.snapshot) + 9, 0)
	+ COALESCE((SELECT sum(octet_length(u.data) + 9) FROM doc_updates u
		WHERE u.doc_id = d.id AND u.seq > d.snapshot_seq), 0) + 9
	FROM documents d WHERE d.id = $1::uuid`

// joinSize estimates docID's opening state; 0 when it cannot be read (the
// join then finds out why).
func (h *hub) joinSize(ctx context.Context, docID string) int64 {
	ctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
	defer cancel()
	var n int64
	if err := h.db.QueryRow(ctx, joinSizeSQL, docID).Scan(&n); err != nil {
		return 0
	}
	return n
}

// Shutdown closes sockets in batches of at least closeMinBatch, at most
// closeMaxBatches of them, spread over the close window.
const (
	closeMinBatch   = 10
	closeMaxBatches = 50
)

// closeSchedule returns, for n sockets, the batch each socket is in (in a
// random order) and when each batch closes, as offsets from the start of
// the window: batch i closes at a random moment of the i-th of equal slots
// of window. Few sockets, or no window, close at once.
func closeSchedule(n int, window time.Duration) (batchOf []int, at []time.Duration) {
	k := min((n+closeMinBatch-1)/closeMinBatch, closeMaxBatches)
	if k <= 1 || window <= 0 {
		k = 1
	}
	order := rand.Perm(n) //nolint:gosec // spreading closes, not security
	batchOf = make([]int, n)
	for pos, i := range order {
		batchOf[i] = pos * k / n
	}
	at = make([]time.Duration, k)
	if k == 1 {
		return batchOf, at
	}
	slot := window / time.Duration(k)
	for i := range at {
		at[i] = time.Duration(i)*slot + rand.N(slot) //nolint:gosec // jitter, not security
	}
	return batchOf, at
}
