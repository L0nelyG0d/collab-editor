package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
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
		// Loopback buffers are fine here: a join that loads the whole log
		// holds it in the heap whatever the socket.
		env := newTestEnv(t)
		c, _ := env.registered()
		id := c.createDoc("Huge")["id"].(string)
		fillLog(t, env, id, 100, 1<<20)
		var err error
		grew := heapGrowth(func() {
			w, res, derr := env.dial(c, id)
			if derr != nil {
				err = fmt.Errorf("dial: %w (response %v)", derr, res)
				return
			}
			time.Sleep(time.Second)
			err = discardUntilSyncDone(w.conn)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("one join of a 100 MiB log: heap grew %d KiB; join limit %d MiB", grew>>10, limit>>20)
		if grew > bound {
			t.Errorf("heap grew %d MiB, want at most %d MiB (join limit + 20%%)", grew>>20, bound>>20)
		}
	})
	t.Run("8 MiB snapshots", func(t *testing.T) {
		env := newTestEnv(t)
		ts := slowServer(env)
		owner, _ := env.registered()
		// 32 sockets, as many as join slots, of four users (a user gets a
		// quarter of the slots), to 16 documents anyone with the link reads.
		const docs, users, sockets = 16, 4, 32
		ids := make([]string, docs)
		for i := range ids {
			ids[i] = owner.createDoc("Wide")["id"].(string)
		}
		readers := linkReaders(t, env, ids, users)
		fillSnapshots(t, env, ids, 8<<20)
		var failed atomic.Int32
		grew := heapGrowth(func() {
			var wg sync.WaitGroup
			for i := range sockets {
				wg.Go(func() {
					conn, err := dialSlow(env, ts.URL, readers[i%users], ids[i%docs])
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
		t.Logf("%d joins of 8 MiB snapshots: heap grew %d KiB; join limit %d MiB", sockets, grew>>10, limit>>20)
		if n := failed.Load(); n > 0 {
			t.Errorf("%d of %d sockets did not reach SYNC_DONE", n, sockets)
		}
		if grew > bound {
			t.Errorf("heap grew %d MiB, want at most %d MiB (join limit + 20%%)", grew>>20, bound>>20)
		}
	})
}

// linkReaders opens ids to anyone with the link, as viewers, and returns n
// new users to read them.
func linkReaders(t *testing.T, env *testEnv, ids []string, n int) []*client {
	t.Helper()
	if _, err := env.srv.DB.Exec(context.Background(),
		`UPDATE documents SET link_role = 'viewer' WHERE id = ANY($1::uuid[])`, ids); err != nil {
		t.Fatal(err)
	}
	readers := make([]*client, n)
	for i := range readers {
		readers[i], _ = env.registered()
	}
	return readers
}

// The opening state is read in pieces: a snapshot and a log row larger than
// one piece arrive whole, as one STATE frame each, between small rows.
func TestSyncJoinSendsLargeValuesInPieces(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Pieces")["id"].(string)
	snap := strings.Repeat("abcdefghij", 104858)  // 1 MiB and 4 bytes: five pieces
	big := strings.Repeat("Z", joinPiece) + "end" // one piece and 3 bytes
	ctx := context.Background()
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET snapshot = convert_to($2, 'UTF8'), snapshot_seq = 1, last_seq = 4
		WHERE id = $1::uuid`, id, snap); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data)
		VALUES ($1::uuid, 2, 'two'), ($1::uuid, 3, convert_to($2, 'UTF8')), ($1::uuid, 4, 'four')`, id, big); err != nil {
		t.Fatal(err)
	}
	_, states, last := env.join(c, id)
	want := []seqMsg{{1, snap}, {2, "two"}, {3, big}, {4, "four"}}
	if len(states) != len(want) || last != 4 {
		t.Fatalf("got %d frames, last seq %d; want %d, 4", len(states), last, len(want))
	}
	for i := range want {
		if states[i].seq != want[i].seq || states[i].data != want[i].data {
			t.Errorf("frame %d: seq %d, %d bytes; want seq %d, %d bytes", i, states[i].seq, len(states[i].data),
				want[i].seq, len(want[i].data))
		}
	}
}

// Rows compacted while a join streams them are replaced by the snapshot
// that took their place: the join sends it and goes on after it.
func TestSyncJoinContinuesAfterCompaction(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Compacted")["id"].(string)
	row := strings.Repeat("r", 200<<10) // one row per piece
	ctx := context.Background()
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data)
		SELECT $1::uuid, s, convert_to($2, 'UTF8') FROM generate_series(1, 3) s`, id, row); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET last_seq = 3 WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	held, hold := make(chan struct{}), make(chan struct{})
	var once sync.Once
	env.srv.hub.onWrite = func(f []byte) {
		if f[0] == msgState && binary.BigEndian.Uint64(f[1:9]) == 1 {
			once.Do(func() { close(held); <-hold })
		}
	}
	w, res, err := env.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	<-held
	// A client compacts up to seq 2 while row 1 is being written.
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET snapshot = 'S2', snapshot_seq = 2 WHERE id = $1::uuid;`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `DELETE FROM doc_updates WHERE doc_id = $1::uuid AND seq <= 2`, id); err != nil {
		t.Fatal(err)
	}
	close(hold)
	states, last := w.readSync()
	got := make([]string, len(states))
	for i, s := range states {
		got[i] = fmt.Sprintf("%d:%d", s.seq, len(s.data))
	}
	if want := []string{"1:204800", "2:2", "3:204800"}; strings.Join(got, " ") != strings.Join(want, " ") || last != 3 {
		t.Fatalf("got frames %v, last seq %d; want %v, 3", got, last, want)
	}
}

// #239: rows are compacted past the joiner's last seq while it streams:
// live updates 4 to 6 come during the join of a 3-row log, and the
// document is compacted to seq 5. The joiner gets the newer snapshot, then
// SYNC_DONE with the last seq of its join (3, below the snapshot's 5), then
// the live updates queued behind its join, 4 and 5 included, though the
// snapshot holds them. A client that keeps the highest seq it has seen and
// ignores updates it already has (Yjs does) converges: it ends at the
// document's last seq and has every row after the snapshot.
func TestSyncJoinCompactedPastItsLastSeq(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Compacted ahead")["id"].(string)
	ctx := context.Background()
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data)
		SELECT $1::uuid, s, convert_to($2, 'UTF8') FROM generate_series(1, 3) s`, id, strings.Repeat("r", 200<<10)); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET last_seq = 3 WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	held, hold := holdFirstState(env)
	joiner, res, err := env.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	<-held
	// Another connection joins after it and writes seq 4 to 6, which the
	// room queues behind the held join.
	writer, _, last := env.join(c, id)
	if last != 3 {
		t.Fatalf("the writer's SYNC_DONE is %d, want 3", last)
	}
	for i := uint32(4); i <= 6; i++ {
		if seq := writer.write(i, fmt.Sprint("u", i)); seq != uint64(i) {
			t.Fatalf("update %d got seq %d", i, seq)
		}
	}
	// A client compacts up to seq 5 while row 1 is being written.
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET snapshot = 'S5', snapshot_seq = 5 WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `DELETE FROM doc_updates WHERE doc_id = $1::uuid AND seq <= 5`, id); err != nil {
		t.Fatal(err)
	}
	close(hold)

	got, have, highest := readJoinThenUpdates(joiner, 3)
	want := "STATE 1 204800 bytes, STATE 5 S5, SYNC_DONE 3, UPDATE 4 u4, UPDATE 5 u5, UPDATE 6 u6"
	if got != want {
		t.Fatalf("the joiner got\n  %s\nwant\n  %s", got, want)
	}
	if d := loadStored(t, id); highest != uint64(d.lastSeq) || !have[uint64(d.snapshotSeq)] || !have[6] {
		t.Fatalf("the joiner ends at seq %d, want the document's last seq %d, with its snapshot (%d) and row 6",
			highest, d.lastSeq, d.snapshotSeq)
	}
}

// holdFirstState holds the first connection's writer at its STATE frame of
// seq 1 (held is closed then) until hold is closed. Not sync.Once: the
// other connections' writers must not wait there too.
func holdFirstState(env *testEnv) (held, hold chan struct{}) {
	held, hold = make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	env.srv.hub.onWrite = func(f []byte) {
		if f[0] == msgState && binary.BigEndian.Uint64(f[1:9]) == 1 && first.CompareAndSwap(false, true) {
			close(held)
			<-hold
		}
	}
	return held, hold
}

// readJoinThenUpdates reads w's opening state and the next n UPDATEs. got
// lists them ("STATE 1 204800 bytes, SYNC_DONE 3, UPDATE 4 u4"), have
// holds every seq seen and highest the highest.
func readJoinThenUpdates(w *wsClient, n int) (got string, have map[uint64]bool, highest uint64) {
	w.t.Helper()
	var seen []string
	have = map[uint64]bool{}
	note := func(item string, seq uint64) {
		seen = append(seen, item)
		highest = max(highest, seq)
		have[seq] = true
	}
	states, done := w.readSync()
	for _, s := range states {
		data := s.data
		if len(data) > 2 {
			data = fmt.Sprintf("%d bytes", len(data))
		}
		note(fmt.Sprintf("STATE %d %s", s.seq, data), s.seq)
	}
	note(fmt.Sprintf("SYNC_DONE %d", done), done)
	for range n {
		f := w.read()
		if f[0] != msgUpdate {
			w.t.Fatalf("after SYNC_DONE got frame type %d, want UPDATE", f[0])
		}
		seq := binary.BigEndian.Uint64(f[1:9])
		note(fmt.Sprintf("UPDATE %d %s", seq, f[9:]), seq)
	}
	return strings.Join(seen, ", "), have, highest
}

// readAtRate reads conn at about rate bytes a second, in 4 KiB reads,
// until SYNC_DONE (nil) or an error. frames counts the messages read whole.
func readAtRate(conn *websocket.Conn, rate int, frames *atomic.Int32) error {
	return readAtRateInto(conn, rate, frames, io.Discard)
}

// readAtRateInto is readAtRate that also writes every byte read to sink.
func readAtRateInto(conn *websocket.Conn, rate int, frames *atomic.Int32, sink io.Writer) error {
	buf := make([]byte, 4<<10)
	total, start := 0, time.Now()
	for {
		_, r, err := conn.Reader(context.Background())
		if err != nil {
			return err
		}
		first, done := true, false
		for err == nil {
			var n int
			n, err = r.Read(buf)
			sink.Write(buf[:n]) //nolint:errcheck // a bytes.Buffer or io.Discard
			if n > 0 && first {
				first, done = false, buf[0] == msgSyncDone
			}
			total += n
			time.Sleep(time.Until(start.Add(time.Duration(float64(total) / float64(rate) * float64(time.Second)))))
		}
		if err != io.EOF {
			return err
		}
		frames.Add(1)
		if done {
			return nil
		}
	}
}

// #225, #237: a slow join keeps its only slot for its grace, then gives it
// to a join that waits, also in the middle of a message, and goes on after
// it. Here: a 0.5 s grace, a 1.5 MiB log of 512 KiB rows (each one message
// of three pieces), read at 256 KiB/s or less, and one slot.
func TestSyncSlowJoinYieldsItsSlot(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 1
	env.srv.hub.setLimits(l)
	env.srv.hub.joinGrace = 500 * time.Millisecond
	ts := slowServer(env)
	slow, _ := env.registered()
	big := slow.createDoc("Big")["id"].(string)
	fillLog(t, env, big, 3, 512<<10)
	conn, err := dialSlow(env, ts.URL, slow, big)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var read atomic.Int32
	slowDone := make(chan error, 1)
	go func() { slowDone <- readAtRate(conn, 256<<10, &read) }()
	time.Sleep(700 * time.Millisecond) // past the slow join's grace

	c, _ := env.registered()
	w, res, err := env.dial(c, c.createDoc("Small")["id"].(string))
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	waited := time.Now()
	if !readFrames(w).untilSyncDone(t, 5*time.Second) {
		t.Fatal("the next join did not open within 5 s while a slow join past its grace held the only slot")
	}
	t.Logf("the next join opened in %v, the slow join had read %d frames", time.Since(waited).Round(time.Millisecond), read.Load())
	if read.Load() >= 3 {
		t.Fatal("the slow join had read every row before the next join opened; the test proves nothing")
	}
	select {
	case err := <-slowDone:
		if err != nil {
			t.Fatalf("the slow join was dropped after %d frames: %v", read.Load(), err)
		}
		if n := read.Load(); n != 4 {
			t.Fatalf("the slow join read %d frames, want 3 rows and SYNC_DONE", n)
		}
		t.Logf("the slow join finished at +%v", time.Since(start).Round(time.Millisecond))
	case <-time.After(60 * time.Second):
		t.Fatalf("the slow join did not finish, read %d frames", read.Load())
	}
}

func TestJoinGateUserShare(t *testing.T) {
	t.Parallel()
	if got := joinsPerUser(32); got != 8 {
		t.Errorf("joinsPerUser(32) = %d, want 8", got)
	}
	if got := joinsPerUser(2); got != 1 {
		t.Errorf("joinsPerUser(2) = %d, want 1", got)
	}
	g := newJoinGate(syncLimits{MaxJoins: 8, MaxJoinBytes: 1 << 20})
	ctx := context.Background()
	a1, _ := g.admit(ctx, 1)
	a2, _ := g.admit(ctx, 1)
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := g.admit(short, 1); err == nil {
		t.Fatal("user 1 got a third of 8 slots, want at most 2")
	}
	b, err := g.admit(ctx, 2)
	if err != nil {
		t.Fatalf("user 2: %v", err)
	}
	if g.contended(1) || g.contended(2) {
		t.Error("the gate reports a waiting join while none waits")
	}
	// A third join of user 1 waits for one of user 1's slots: user 1's
	// joins must yield, user 2's need not.
	waiting, stopWaiting := context.WithCancel(ctx)
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		if tk, err := g.admit(waiting, 1); err == nil {
			tk.release()
		}
	}()
	for !g.contended(1) {
		time.Sleep(time.Millisecond)
	}
	if g.contended(2) {
		t.Error("user 2's joins must yield while only user 1's join waits for user 1's slot")
	}
	stopWaiting()
	<-waited
	if g.contended(1) {
		t.Error("the gate still counts a join that stopped waiting")
	}
	for _, tk := range []*joinTicket{a1, a2, b, a1} { // a second release is a no-op
		tk.release()
	}
	if n := len(g.users); n != 0 {
		t.Errorf("%d users left in the gate after every release, want 0", n)
	}
	if !g.slots.TryAcquire(8) {
		t.Error("the slots were not all returned")
	}
}

// #238: on an idle pod, a client that reads its opening state slowly still
// opens the document: nothing waits for its slot, so nothing takes it away.
// Here a 2 MiB log of 64 KiB rows, read through a 16 KiB socket at a few
// hundred KiB/s (about 8 s locally), against a grace of 0.5 s and a
// minimum rate of 1 MiB/s (2.5 s for this size).
func TestSyncSlowClientOpensOnIdlePod(t *testing.T) {
	env := newTestEnv(t)
	env.srv.hub.joinGrace, env.srv.hub.joinMinRate = 500*time.Millisecond, 1<<20
	ts := slowServer(env)
	c, _ := env.registered()
	id := c.createDoc("Big")["id"].(string)
	fillLog(t, env, id, 32, 64<<10)
	conn, err := dialSlow(env, ts.URL, c, id)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var read atomic.Int32
	if err := trickle(conn, 60*time.Millisecond, &read); err != nil {
		t.Fatalf("the slow client was dropped on an idle pod after %d of 33 frames, at +%v: %v",
			read.Load(), time.Since(start).Round(time.Millisecond), err)
	}
	t.Logf("the slow client opened the 2 MiB log in %v (%d frames)", time.Since(start).Round(time.Millisecond), read.Load())
}

// #237: joins that read just above the minimum rate, and so are never
// dropped, must not keep another user's join waiting for the whole of
// theirs. Four accounts (one slot each of 4) read a 2 MiB log through
// 16 KiB sockets at a few hundred KiB/s (about 8 s locally), above the
// minimum of 128 KiB/s (16.5 s for this size with a 0.5 s grace); a fifth
// user's small document must open within 2 s, and every reader still
// finishes.
func TestSyncSlowJoinsYieldSlotsToWaitingJoin(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 4
	env.srv.hub.setLimits(l)
	env.srv.hub.joinGrace = 500 * time.Millisecond
	ts := slowServer(env)
	owner, _ := env.registered()
	big := owner.createDoc("Big")["id"].(string)
	fillLog(t, env, big, 32, 64<<10)
	readers := linkReaders(t, env, []string{big}, 4)
	errs := make(chan error, len(readers))
	for _, r := range readers {
		conn, err := dialSlow(env, ts.URL, r, big)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			var read atomic.Int32
			if err := trickle(conn, 50*time.Millisecond, &read); err != nil {
				errs <- fmt.Errorf("a reader was dropped after %d of 33 frames: %w", read.Load(), err)
				return
			}
			errs <- nil
		}()
	}
	time.Sleep(700 * time.Millisecond) // the four joins hold every slot

	c, _ := env.registered()
	w, res, err := env.dial(c, c.createDoc("Small")["id"].(string))
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	start := time.Now()
	if !readFrames(w).untilSyncDone(t, 2*time.Second) {
		t.Fatal("the fifth user's join did not open within 2 s while four slow joins held the slots")
	}
	t.Logf("the fifth user opened in %v", time.Since(start).Round(time.Millisecond))
	for range readers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// #246: a join past its lease yields its slot between the 64 KiB fragments
// of a snapshot, not only between its 255 KiB pieces, so a client that
// reads each fragment just within its write timeout keeps another user's
// join waiting for about one fragment, not for the rest of the piece. Here:
// one slot, a 0.5 s grace, a 240 KiB snapshot (one piece, four fragments)
// read at 48 KiB/s, about 1.3 s a fragment and 5 s for the piece. The next
// join must open within 3 s, and the slow join then gets the snapshot
// byte for byte.
func TestSyncSlowSnapshotYieldsBetweenFragments(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 1
	env.srv.hub.setLimits(l)
	env.srv.hub.joinGrace = 500 * time.Millisecond
	ts := slowServer(env)
	slow, _ := env.registered()
	big := slow.createDoc("Big")["id"].(string)
	const size = 240 << 10
	fillSnapshots(t, env, []string{big}, size)
	var want []byte
	if err := env.srv.DB.QueryRow(context.Background(),
		`SELECT snapshot FROM documents WHERE id = $1::uuid`, big).Scan(&want); err != nil {
		t.Fatal(err)
	}
	conn, err := dialSlow(env, ts.URL, slow, big)
	if err != nil {
		t.Fatal(err)
	}
	var read atomic.Int32
	var got bytes.Buffer
	slowDone := make(chan error, 1)
	go func() { slowDone <- readAtRateInto(conn, 48<<10, &read, &got) }()
	time.Sleep(700 * time.Millisecond) // past the slow join's grace

	c, _ := env.registered()
	w, res, err := env.dial(c, c.createDoc("Small")["id"].(string))
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	waited := time.Now()
	if !readFrames(w).untilSyncDone(t, 3*time.Second) {
		t.Fatal("the next join did not open within 3 s: the slow join past its grace kept the only slot for the rest of its snapshot piece")
	}
	t.Logf("the next join opened in %v", time.Since(waited).Round(time.Millisecond))
	if read.Load() > 0 {
		t.Fatal("the slow join had read its whole snapshot before the next join opened; the test proves nothing")
	}
	select {
	case err := <-slowDone:
		if err != nil {
			t.Fatalf("the slow join was dropped after %d frames: %v", read.Load(), err)
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("the slow join did not finish, read %d frames", read.Load())
	}
	b := got.Bytes()
	if n := read.Load(); n != 2 || len(b) != 9+size+9 {
		t.Fatalf("the slow join read %d messages of %d bytes, want the snapshot and SYNC_DONE, %d bytes", n, len(b), 9+size+9)
	}
	if b[0] != msgState || !bytes.Equal(b[9:9+size], want) || b[9+size] != msgSyncDone {
		t.Fatal("the snapshot that the slow join read differs from the stored one")
	}
}
