package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Joins of large documents and slow readers (#225).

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
