package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Joins of large documents and slow readers (#225, #226).

// randomBytesSQL is a subquery of n random bytes (n a multiple of 16);
// random so that TOAST cannot compress them. Uncorrelated, so a statement
// computes it once and every row it writes gets the same bytes.
func randomBytesSQL(n int) string {
	return `(SELECT string_agg(decode(md5(random()::text || g::text), 'hex'), ''::bytea)
		FROM generate_series(1, ` + strconv.Itoa(n/16) + `) g)`
}

// fillLog gives docID a log of rows rows of size random bytes each, after
// no snapshot, as if that many large updates had been written.
func fillLog(t *testing.T, env *testEnv, docID string, rows, size int) {
	t.Helper()
	ctx := context.Background()
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data)
		SELECT $1::uuid, s, `+randomBytesSQL(size)+` FROM generate_series(1, $2::int) s`, docID, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET last_seq = $2 WHERE id = $1::uuid`, docID, rows); err != nil {
		t.Fatal(err)
	}
}

// fillSnapshots gives every document of ids the same random snapshot of
// size bytes.
func fillSnapshots(t *testing.T, env *testEnv, ids []string, size int) {
	t.Helper()
	if _, err := env.srv.DB.Exec(context.Background(),
		`UPDATE documents SET snapshot = `+randomBytesSQL(size)+` WHERE id = ANY($1::uuid[])`, ids); err != nil {
		t.Fatal(err)
	}
}

// slowServer serves env's server behind a listener with 16 KiB send
// buffers, so with dialSlow a state waits in the server's heap, as on a
// real network, instead of in loopback buffers of megabytes.
func slowServer(env *testEnv) *httptest.Server {
	ts := httptest.NewUnstartedServer(env.srv.Handler())
	ts.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conn.(*net.TCPConn).SetWriteBuffer(16 << 10) //nolint:errcheck // best effort
		}
	}
	ts.Start()
	env.t.Cleanup(ts.Close)
	env.t.Cleanup(env.srv.Shutdown) // runs first: closes the WebSocket connections
	return ts
}

// trickle reads one frame of conn every interval, discarding it, until
// SYNC_DONE (nil) or an error. frames counts the frames read.
func trickle(conn *websocket.Conn, every time.Duration, frames *atomic.Int32) error {
	head := make([]byte, 1)
	for {
		time.Sleep(every)
		_, r, err := conn.Reader(context.Background())
		if err != nil {
			return err
		}
		if _, err := io.ReadFull(r, head); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		frames.Add(1)
		if head[0] == msgSyncDone {
			return nil
		}
	}
}

// #225: one socket that reads a large opening state slowly must not hold
// the join budget from everyone else. Five other users open small
// documents while it is still joining, each within 2 s.
func TestSyncSlowJoinDoesNotBlockOthers(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoinBytes = 8 << 20 // the log below is twice the budget
	env.srv.hub.setLimits(l)
	ts := slowServer(env)
	slow, _ := env.registered()
	big := slow.createDoc("Big")["id"].(string)
	fillLog(t, env, big, 16, 1<<20)

	conn, err := dialSlow(env, ts.URL, slow, big)
	if err != nil {
		t.Fatal(err)
	}
	var read atomic.Int32
	slowDone := make(chan error, 1)
	go func() { slowDone <- trickle(conn, 500*time.Millisecond, &read) }()
	time.Sleep(300 * time.Millisecond) // the slow join is admitted and stalls

	for i := range 5 {
		c, _ := env.registered()
		id := c.createDoc("Small")["id"].(string)
		w, res, err := env.dial(c, id)
		if err != nil {
			t.Fatalf("dial: %v (response %v)", err, res)
		}
		start := time.Now()
		if !readFrames(w).untilSyncDone(t, 2*time.Second) {
			t.Fatalf("user %d's join did not open within 2 s while a slow reader was joining (it had read %d frames)",
				i+1, read.Load())
		}
		t.Logf("user %d opened in %v", i+1, time.Since(start).Round(time.Millisecond))
	}
	select {
	case err := <-slowDone:
		t.Fatalf("the slow join ended before the others opened (%v); the test proves nothing", err)
	default:
	}
}

// #225: one user's joins take at most their share of the join slots, so a
// user who stalls many joins cannot keep everyone else's documents from
// opening. With 2 slots, user A stalls two joins (never reading) and user
// B still opens a document.
func TestSyncStalledJoinsOfOneUserLeaveSlots(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 2
	env.srv.hub.setLimits(l)
	ts := slowServer(env)
	a, _ := env.registered()
	big := a.createDoc("Big")["id"].(string)
	fillLog(t, env, big, 4, 1<<20)
	for range 2 {
		if _, err := dialSlow(env, ts.URL, a, big); err != nil { // never read
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond) // both of A's joins are at the gate or stalled

	b, _ := env.registered()
	id := b.createDoc("Small")["id"].(string)
	w, res, err := env.dial(b, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	start := time.Now()
	if !readFrames(w).untilSyncDone(t, 2*time.Second) {
		t.Fatal("user B's join did not open within 2 s while user A stalled two joins")
	}
	t.Logf("user B opened in %v", time.Since(start).Round(time.Millisecond))
}

// heapGrowth runs f and returns how far the heap grew over where it started
// at its peak, sampled every 2 ms. The GC runs at 10% growth so the samples
// show live memory, as GOMEMLIMIT makes it in the pod, not garbage waiting
// for a lazy collection. Not for parallel tests: it measures the process.
func heapGrowth(f func()) int64 {
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak atomic.Uint64
	stop, sampled := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampled)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	<-sampled
	return int64(peak.Load()) - int64(base)
}

// #226: the join budget bounds the memory of the opening state, also for a
// document larger than the whole budget (a 100 MiB log) and for snapshots
// of several MiB, where loading copies the state more than once. The heap
// grows by at most the join limit plus 20%.
func TestSyncLargeJoinMemoryBounded(t *testing.T) {
	limit := defaultSyncLimits.MaxJoinBytes
	bound := limit + limit/5
	t.Run("log over the budget", func(t *testing.T) {
		env := newTestEnv(t)
		ts := slowServer(env)
		c, _ := env.registered()
		id := c.createDoc("Huge")["id"].(string)
		fillLog(t, env, id, 100, 1<<20)
		var err error
		grew := heapGrowth(func() {
			var conn *websocket.Conn
			if conn, err = dialSlow(env, ts.URL, c, id); err != nil {
				return
			}
			time.Sleep(time.Second)
			err = discardUntilSyncDone(conn)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("one join of a 100 MiB log: heap grew %d MiB; join limit %d MiB", grew>>20, limit>>20)
		if grew > bound {
			t.Errorf("heap grew %d MiB, want at most %d MiB (join limit + 20%%)", grew>>20, bound>>20)
		}
	})
	t.Run("8 MiB snapshots", func(t *testing.T) {
		env := newTestEnv(t)
		ts := slowServer(env)
		c, _ := env.registered()
		const docs, sockets = 16, 100
		ids := make([]string, docs)
		for i := range ids {
			ids[i] = c.createDoc("Wide")["id"].(string)
		}
		fillSnapshots(t, env, ids, 8<<20)
		var failed atomic.Int32
		grew := heapGrowth(func() {
			var wg sync.WaitGroup
			for i := range sockets {
				wg.Go(func() {
					conn, err := dialSlow(env, ts.URL, c, ids[i%docs])
					if err == nil {
						time.Sleep(time.Second)
						err = discardUntilSyncDone(conn)
					}
					if err != nil {
						failed.Add(1)
						t.Error(err)
					}
				})
			}
			wg.Wait()
		})
		t.Logf("%d joins of 8 MiB snapshots: heap grew %d MiB; join limit %d MiB", sockets, grew>>20, limit>>20)
		if n := failed.Load(); n > 0 {
			t.Errorf("%d of %d sockets did not reach SYNC_DONE", n, sockets)
		}
		if grew > bound {
			t.Errorf("heap grew %d MiB, want at most %d MiB (join limit + 20%%)", grew>>20, bound>>20)
		}
	})
}
