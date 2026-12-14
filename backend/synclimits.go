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
	// until its SYNC_DONE is written to the socket (SYNC_MAX_JOINS). One
	// user holds at most a quarter of them (joinsPerUser).
	MaxJoins int
	// MaxJoinBytes bounds the opening-state bytes in memory over all joins
	// in progress (SYNC_MAX_JOIN_MB). Each join streams its state and holds
	// one share (joinShare, 512 KiB) of it at a time, whatever the size of
	// the document; a join waits for a share when the budget is taken.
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
// staggered closes together: the close window and a 5 s margin, at least
// 10 s. run returns once the last batch is posted (hubDone), without
// waiting for its close handshakes, so the last batch may see 1006 instead
// of 1001; the clients reconnect either way.
func shutdownTimeout(closeWindow time.Duration) time.Duration {
	return max(10*time.Second, closeWindow+5*time.Second)
}

// joinGate admits joins, at most MaxJoins at a time and at most perUser of
// them for one user (#225), in arrival order, and holds the opening-state
// budget that admitted joins take shares of while they stream
// (syncjoin.go).
type joinGate struct {
	slots   *semaphore.Weighted
	bytes   *semaphore.Weighted
	perUser int64

	mu    sync.Mutex
	users map[int64]*userJoins
	// waiting counts the joins waiting for a slot of the pod (under mu).
	waiting int
}

// userJoins are one user's joins at the gate: admitted or waiting.
type userJoins struct {
	slots *semaphore.Weighted
	refs  int
	// waiting counts the user's joins waiting for one of the user's slots
	// (under the gate's mu).
	waiting int
}

// joinsPerUser is one user's share of the join slots: a quarter, so that
// stalling every slot takes at least four accounts.
func joinsPerUser(maxJoins int) int64 { return int64(max(1, maxJoins/4)) }

func newJoinGate(l syncLimits) *joinGate {
	return &joinGate{
		slots:   semaphore.NewWeighted(int64(l.MaxJoins)),
		bytes:   semaphore.NewWeighted(max(l.MaxJoinBytes, joinShare)),
		perUser: joinsPerUser(l.MaxJoins),
		users:   map[int64]*userJoins{},
	}
}

// joinTicket is one admitted join; release returns its slots, once.
type joinTicket struct {
	gate *joinGate
	user int64
	once sync.Once
}

// admit waits for one of user's slots, then for a slot of the pod. It
// returns ctx's error when ctx ends first.
func (g *joinGate) admit(ctx context.Context, user int64) (*joinTicket, error) {
	u := g.userJoins(user)
	if err := g.acquire(ctx, u.slots, &u.waiting); err != nil {
		g.forget(user)
		return nil, err
	}
	if err := g.acquire(ctx, g.slots, &g.waiting); err != nil {
		u.slots.Release(1)
		g.forget(user)
		return nil, err
	}
	return &joinTicket{gate: g, user: user}, nil
}

// acquire takes one slot of s, counted in *waiting while it waits.
func (g *joinGate) acquire(ctx context.Context, s *semaphore.Weighted, waiting *int) error {
	if s.TryAcquire(1) {
		return nil
	}
	g.mu.Lock()
	*waiting++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		*waiting--
		g.mu.Unlock()
	}()
	return s.Acquire(ctx, 1)
}

// contended: a join waits for a slot of the pod, or for one of user's.
// An admitted join that has held its slot long enough then yields it
// (syncjoin.go, yieldSlot).
func (g *joinGate) contended(user int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting > 0 {
		return true
	}
	u := g.users[user]
	return u != nil && u.waiting > 0
}

func (g *joinGate) userJoins(user int64) *userJoins {
	g.mu.Lock()
	defer g.mu.Unlock()
	u := g.users[user]
	if u == nil {
		u = &userJoins{slots: semaphore.NewWeighted(g.perUser)}
		g.users[user] = u
	}
	u.refs++
	return u
}

// forget drops one reference to user's joins, and the entry with the last.
func (g *joinGate) forget(user int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if u := g.users[user]; u != nil {
		if u.refs--; u.refs == 0 {
			delete(g.users, user)
		}
	}
}

func (t *joinTicket) release() {
	t.once.Do(func() {
		g := t.gate
		g.slots.Release(1)
		g.mu.Lock()
		u := g.users[t.user]
		g.mu.Unlock()
		u.slots.Release(1)
		g.forget(t.user)
	})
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
