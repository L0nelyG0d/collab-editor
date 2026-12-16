package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Sync memory per pod (#182).

func TestSyncLimitsFromEnv(t *testing.T) {
	t.Parallel()
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	got, err := syncLimitsFromEnv(env())
	if err != nil || got != defaultSyncLimits {
		t.Fatalf("defaults: got %+v, %v", got, err)
	}
	if defaultSyncLimits.MaxJoins != 32 || defaultSyncLimits.MaxJoinBytes != 64<<20 ||
		defaultSyncLimits.MaxQueued != 8<<20 || defaultSyncLimits.CloseWindow != 5*time.Second {
		t.Fatalf("defaults changed: %+v", defaultSyncLimits)
	}
	got, err = syncLimitsFromEnv(env("SYNC_MAX_JOINS", "4", "SYNC_MAX_JOIN_MB", "16",
		"SYNC_MAX_QUEUED_MB", "2", "SYNC_CLOSE_WINDOW", "1500ms"))
	want := syncLimits{MaxJoins: 4, MaxJoinBytes: 16 << 20, MaxQueued: 2 << 20, CloseWindow: 1500 * time.Millisecond}
	if err != nil || got != want {
		t.Fatalf("overrides: got %+v, %v; want %+v", got, err, want)
	}
	if got, err = syncLimitsFromEnv(env("SYNC_CLOSE_WINDOW", "0s")); err != nil || got.CloseWindow != 0 {
		t.Fatalf("no window: got %+v, %v", got, err)
	}
	for _, bad := range [][2]string{
		{"SYNC_MAX_JOINS", "0"}, {"SYNC_MAX_JOINS", "x"}, {"SYNC_MAX_JOINS", "10001"},
		{"SYNC_MAX_JOIN_MB", "0"}, {"SYNC_MAX_JOIN_MB", "4097"},
		{"SYNC_MAX_QUEUED_MB", "1"}, {"SYNC_MAX_QUEUED_MB", "1025"},
		{"SYNC_CLOSE_WINDOW", "5"}, {"SYNC_CLOSE_WINDOW", "-1s"}, {"SYNC_CLOSE_WINDOW", "21s"},
	} {
		_, err := syncLimitsFromEnv(env(bad[0], bad[1]))
		if err == nil || !strings.Contains(err.Error(), bad[0]) {
			t.Errorf("%s=%s: got %v, want an error naming the variable", bad[0], bad[1], err)
		}
	}
}

// The shutdown, close window included, fits the pod's 30 s grace period.
func TestShutdownTimeoutFitsGracePeriod(t *testing.T) {
	t.Parallel()
	if got := shutdownTimeout(0); got != 10*time.Second {
		t.Fatalf("no window: %v, want 10s", got)
	}
	if got := shutdownTimeout(defaultSyncLimits.CloseWindow); got != 10*time.Second {
		t.Fatalf("default window: %v, want 10s", got)
	}
	if got := shutdownTimeout(maxCloseWindow); got >= 30*time.Second {
		t.Fatalf("largest window: %v, want under the 30 s grace period", got)
	}
}

func TestCloseSchedule(t *testing.T) {
	t.Parallel()
	const window = time.Second
	batchOf, at := closeSchedule(100, window)
	if len(at) != 10 {
		t.Fatalf("100 sockets: %d batches, want 10", len(at))
	}
	sizes := make([]int, len(at))
	for _, b := range batchOf {
		sizes[b]++
	}
	slot := window / 10
	for i, d := range at {
		if sizes[i] != 10 {
			t.Errorf("batch %d has %d sockets, want 10", i, sizes[i])
		}
		if lo := time.Duration(i) * slot; d < lo || d >= lo+slot {
			t.Errorf("batch %d at %v, want in [%v, %v)", i, d, lo, lo+slot)
		}
	}
	if _, at := closeSchedule(5000, window); len(at) != closeMaxBatches {
		t.Errorf("5000 sockets: %d batches, want %d", len(at), closeMaxBatches)
	}
	for _, c := range []struct {
		n      int
		window time.Duration
	}{{0, window}, {closeMinBatch, window}, {100, 0}} {
		batchOf, at := closeSchedule(c.n, c.window)
		if len(at) != 1 || at[0] != 0 || len(batchOf) != c.n {
			t.Errorf("%d sockets over %v: batches at %v, want one at once", c.n, c.window, at)
		}
	}
}

// frameReader reads frames in the background, so a test can wait for one
// with a deadline without closing the socket (a cancelled Read closes it).
type frameReader struct {
	frames chan []byte
	err    chan error
}

func readFrames(w *wsClient) *frameReader {
	r := &frameReader{frames: make(chan []byte, 64), err: make(chan error, 1)}
	go func() {
		for {
			_, data, err := w.conn.Read(context.Background())
			if err != nil {
				r.err <- err
				return
			}
			r.frames <- data
		}
	}()
	return r
}

// untilSyncDone waits up to d for SYNC_DONE; false when it did not come.
func (r *frameReader) untilSyncDone(t *testing.T, d time.Duration) bool {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case f := <-r.frames:
			if f[0] == msgSyncDone {
				return true
			}
		case err := <-r.err:
			t.Fatalf("connection ended before SYNC_DONE: %v", err)
		case <-timeout:
			return false
		}
	}
}

// With one join slot, a second join (to another document) gets its state
// only after the first join's SYNC_DONE is written.
func TestSyncJoinWaitsForAFreeSlot(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 1
	env.srv.hub.setLimits(l)
	held, hold := make(chan struct{}), make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release) // runs before the server shuts down
	env.srv.hub.onWrite = func(f []byte) {
		if f[0] == msgSyncDone {
			holdOnce.Do(func() { close(held); <-hold })
		}
	}
	c, _ := env.registered()
	first, second := c.createDoc("First")["id"].(string), c.createDoc("Second")["id"].(string)

	w1, res, err := env.dial(c, first)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	select {
	case <-held:
	case <-time.After(wsTimeout):
		t.Fatal("the first join never reached SYNC_DONE")
	}
	w2, res, err := env.dial(c, second)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	r2 := readFrames(w2)
	if r2.untilSyncDone(t, 500*time.Millisecond) {
		t.Fatal("the second join got SYNC_DONE while the first join held the only slot")
	}
	release()
	if !readFrames(w1).untilSyncDone(t, wsTimeout) {
		t.Fatal("the first join got no SYNC_DONE")
	}
	if !r2.untilSyncDone(t, wsTimeout) {
		t.Fatal("the second join got no SYNC_DONE after the slot was freed")
	}
}

// #255: an AWARENESS sent while the join waits at the gate is not lost.
// Its latest state reaches the room once the join is admitted, so the
// others see the newcomer at once and introduce themselves to it, instead
// of after the awareness renewal (about 15 s). Only one small frame is kept
// per waiting socket: a larger one is not, nor the older state it replaces.
func TestSyncAwarenessWhileWaitingAtGate(t *testing.T) {
	t.Parallel()
	large := append([]byte{msgAwareness}, strings.Repeat("a", maxHeldAwareness)...)
	for _, tt := range []struct {
		name string
		sent [][]byte
		want []byte // what the room gets when the join is admitted; nil: nothing
	}{
		{"latest state", [][]byte{{msgAwareness, 1, 1}, {msgAwareness, 2, 2, 2}}, []byte{msgAwareness, 2, 2, 2}},
		{"too large to keep", [][]byte{{msgAwareness, 1, 1}, large}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			h := env.srv.hub
			owner, editor := awarenessAtGate(t, env, tt.sent)
			ownerFrames := readFrames(owner)
			if tt.want == nil {
				// The editor's next state, sent after its join, is the first
				// the owner gets.
				tt.want = []byte{msgAwareness, 4}
				editor.send(tt.want)
			}
			select {
			case f := <-ownerFrames.frames:
				if !bytes.Equal(f, tt.want) {
					t.Fatalf("the owner got %d bytes %.16x, want the editor's awareness %x", len(f), f, tt.want)
				}
			case err := <-ownerFrames.err:
				t.Fatalf("the owner's socket ended: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("the awareness the editor sent while its join waited at the gate never reached the owner")
			}
			// The owner introduces itself to the newcomer, as clients do.
			reply := []byte{msgAwareness, 3}
			owner.send(reply)
			if f := editor.read(); !bytes.Equal(f, reply) {
				t.Fatalf("the editor got %x, want the owner's awareness %x", f, reply)
			}
			waitGauges(t, h, syncStatsGauges{open: 3, joined: 3}, "everyone joined")
		})
	}
}

// awarenessAtGate joins the owner of a shared document, holds the only join
// slot with another join, has the editor send frames while its join waits
// at the gate, then frees the slot and reads the editor's opening state.
func awarenessAtGate(t *testing.T, env *testEnv, frames [][]byte) (owner, editor *wsClient) {
	t.Helper()
	l := defaultSyncLimits
	l.MaxJoins = 1
	env.srv.hub.setLimits(l)
	s := env.sharedDoc()
	owner, _, _ = env.join(s.owner, s.id)
	editor, blocker, release := editorAtGate(t, env, s, 1, frames)
	release()
	if !readFrames(blocker).untilSyncDone(t, wsTimeout) {
		t.Fatal("the blocking join got no SYNC_DONE")
	}
	if _, last := editor.readSync(); last != 0 {
		t.Fatalf("the editor's SYNC_DONE at seq %d, want 0", last)
	}
	return owner, editor
}

// editorAtGate holds the only join slot (MaxJoins must be 1) with another
// join of s's owner, the blocker, and dials s's editor, whose join then waits
// at the gate. joined is the number of sockets already joined. The editor
// sends frames, and the room has handled them, before editorAtGate returns;
// release frees the slot.
func editorAtGate(t *testing.T, env *testEnv, s sharedDoc, joined int64, frames [][]byte) (editor, blocker *wsClient, release func()) {
	t.Helper()
	h := env.srv.hub
	held, hold := make(chan struct{}), make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	release = func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release) // runs before the server shuts down
	h.onWrite = func(f []byte) {
		if f[0] == msgSyncDone {
			holdOnce.Do(func() { close(held); <-hold })
		}
	}
	other := s.owner.createDoc("Other")["id"].(string)
	blocker, res, err := env.dial(s.owner, other)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	select {
	case <-held:
	case <-time.After(wsTimeout):
		t.Fatal("the blocking join never reached SYNC_DONE")
	}

	editor, res, err = env.dial(s.editor, s.id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	atGate := syncStatsGauges{open: joined + 2, joining: 1, joined: joined + 1}
	waitGauges(t, h, atGate, "the editor's join at the gate")
	for _, f := range frames {
		editor.send(f)
	}
	// Every frame is read, and the room has handled them, before the join
	// is admitted.
	deadline := time.Now().Add(wsTimeout)
	for h.stats.framesIn.Load() < uint64(len(frames)) {
		if time.Now().After(deadline) {
			t.Fatalf("the server read %d frames, want %d", h.stats.framesIn.Load(), len(frames))
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the read loop posts the frame it just read
	rm := h.acquire(s.id, false)
	done := make(chan struct{})
	rm.post(func() { close(done) })
	<-done
	h.release(rm)
	waitGauges(t, h, atGate, "the editor still at the gate")
	return editor, blocker, release
}

// #353: the AWARENESS a socket sent while its join waited at the gate goes
// to the room only when the join is admitted. A join refused while it
// waited drops it: the room never sees the cursor and name of a user whose
// access was removed, or of a socket to a document trashed meanwhile, and
// nothing of it is kept or stored.
func TestSyncAwarenessAtGateDroppedWhenJoinRefused(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		refuse func(t *testing.T, s sharedDoc)
		code   websocket.StatusCode
	}{
		{"membership removed", func(t *testing.T, s sharedDoc) {
			eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
			if r := s.owner.do("DELETE", "/api/documents/"+s.id+"/members/"+eu, nil); r.Code != http.StatusNoContent {
				t.Fatalf("remove the editor = %d %s, want 204", r.Code, r.Raw)
			}
		}, closeForbidden},
		// Trashed through another server, so this one's room stays open and
		// only the join's own check finds it.
		{"document trashed elsewhere", func(t *testing.T, s sharedDoc) {
			if _, err := testDB(t).Exec(context.Background(),
				"UPDATE documents SET trashed_at = now() WHERE id = $1::uuid", s.id); err != nil {
				t.Fatal(err)
			}
		}, closeNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			h := env.srv.hub
			l := defaultSyncLimits
			l.MaxJoins = 1
			h.setLimits(l)
			s := env.sharedDoc()
			owner, _, _ := env.join(s.owner, s.id)
			viewer, _, _ := env.join(s.viewer, s.id)
			editor, blocker, release := editorAtGate(t, env, s, 2, [][]byte{{msgAwareness, 1, 1}})
			ownerFrames := readFrames(owner)

			tt.refuse(t, s)
			release()
			if !readFrames(blocker).untilSyncDone(t, wsTimeout) {
				t.Fatal("the blocking join got no SYNC_DONE")
			}
			editor.expectClose(tt.code)
			waitGauges(t, h, syncStatsGauges{open: 3, joined: 3}, "the refused join gone")

			// The room handles frames in order, so a broadcast of the held
			// state would reach the owner before the viewer's next state.
			mark := []byte{msgAwareness, 9}
			viewer.send(mark)
			select {
			case f := <-ownerFrames.frames:
				if !bytes.Equal(f, mark) {
					t.Fatalf("the owner got %x before the viewer's awareness %x: the awareness held for the refused join was broadcast", f, mark)
				}
			case err := <-ownerFrames.err:
				t.Fatalf("the owner's socket ended: %v", err)
			case <-time.After(wsTimeout):
				t.Fatal("the viewer's awareness never reached the owner")
			}
			if n, last := storedUpdates(t, s.id); n != 0 || last != 0 {
				t.Fatalf("stored %d rows, last seq %d, want none", n, last)
			}
		})
	}
}

// A client that stops reading is dropped once its live queue passes the cap
// (8 MiB by default); the others in the room keep receiving every update.
func TestSyncSlowReaderDroppedAtQueueCap(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	writer, _, _ := env.join(s.owner, s.id)
	reader, _, _ := env.join(s.editor, s.id)
	stuck, _, _ := env.join(s.viewer, s.id) // never reads below until the end

	// 32 MiB: more than the cap plus what the loopback socket buffers hold,
	// and less than the old cap of 64 MiB.
	payload := strings.Repeat("u", 512<<10)
	const n = 64
	for i := uint32(1); i <= n; i++ {
		writer.send(updateFrame(i, payload))
		seq := writer.expectAck(i)
		reader.expectUpdate(seq, payload)
	}
	writer.send(updateFrame(n+1, "after"))
	seq := writer.expectAck(n + 1)
	reader.expectUpdate(seq, "after")

	got := 0
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	for {
		_, data, err := stuck.conn.Read(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the stuck client was not dropped; it read %d updates", got)
			}
			break
		}
		if data[0] == msgUpdate {
			got++
		}
	}
	if got >= n {
		t.Fatalf("the stuck client read all %d updates before it was dropped, want fewer", got)
	}
}

// Shutdown closes 100 sockets in batches over the close window, not in one
// instant, and finishes within the window.
func TestSyncShutdownSpreadsCloses(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	const window = 2 * time.Second
	l := defaultSyncLimits
	l.CloseWindow = window
	env.srv.hub.setLimits(l)
	c, _ := env.registered()
	const docs, perDoc = 10, 10
	var clients []*wsClient
	for range docs {
		id := c.createDoc("Shutdown")["id"].(string)
		for range perDoc {
			w, _, _ := env.join(c, id)
			clients = append(clients, w)
		}
	}
	closedAt := make([]time.Time, len(clients))
	codes := make([]websocket.StatusCode, len(clients))
	var wg sync.WaitGroup
	for i, w := range clients {
		wg.Go(func() {
			_, _, err := w.conn.Read(context.Background())
			closedAt[i], codes[i] = time.Now(), websocket.CloseStatus(err)
		})
	}
	start := time.Now()
	env.srv.Shutdown()
	took := time.Since(start)
	wg.Wait()

	first, last := closedAt[0], closedAt[0]
	perBucket := map[int64]int{}
	for i, at := range closedAt {
		if codes[i] != websocket.StatusGoingAway {
			t.Errorf("socket %d closed with %v, want 1001", i, codes[i])
		}
		first, last = minTime(first, at), maxTime(last, at)
		perBucket[at.Sub(start).Milliseconds()/50]++
	}
	t.Logf("shutdown took %v; closes from +%v to +%v in %d buckets of 50 ms",
		took, first.Sub(start), last.Sub(start), len(perBucket))
	if took > window+2*time.Second {
		t.Errorf("shutdown took %v, want at most the %v window", took, window)
	}
	if spread := last.Sub(first); spread < window/2 {
		t.Errorf("closes spread over %v, want at least %v", spread, window/2)
	}
	if end := last.Sub(start); end > window+2*time.Second || end >= 30*time.Second {
		t.Errorf("last close at +%v, want within the window and the grace period", end)
	}
	for b, n := range perBucket {
		if n > 3*closeMinBatch {
			t.Errorf("%d sockets closed within 50 ms (bucket %d), want batches", n, b)
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// A reconnect wave: 200 sockets open at once to documents with a 1 MiB
// state. The heap stays within syncHeapBound above where it started, and
// every socket reaches SYNC_DONE. The clients are slow, as on real
// networks: nothing is read for the first second, and both ends have small
// socket buffers, so the state waits in the server's heap, where the limit
// applies, instead of in loopback buffers of megabytes. Not parallel: it
// measures the heap of the whole test process. The GC runs at 10% growth so
// the samples show live memory, as GOMEMLIMIT makes it in the pod, not
// garbage waiting for a lazy collection.
func TestSyncJoinWaveMemoryBounded(t *testing.T) {
	bound := syncHeapBound()
	t.Run("wave", func(t *testing.T) {
		grew := joinWave(t, 0)
		if grew > bound {
			t.Errorf("heap grew %d MiB, want at most %d MiB", grew>>20, bound>>20)
		}
	})
	// #258: the bound must catch a regression. Here every join in progress
	// holds 1.5 MiB more until its SYNC_DONE, three times its share: about
	// 48 MiB more at the peak with the 32 join slots, about 70 MiB in all,
	// which the old bound at the join budget plus 20% (76.8 MiB) let through.
	t.Run("bloated joins are caught", func(t *testing.T) {
		grew := joinWave(t, 3*joinShare)
		if grew <= bound {
			t.Errorf("joins holding 1.5 MiB more each grew the heap by %d MiB, within the bound of %d MiB: "+
				"the bound misses this regression", grew>>20, bound>>20)
		}
	})
}

// syncHeapBound is how much the sync memory tests let the heap grow: twice
// the documented ceiling of the opening state with the default limits, the
// join slots times one share each (32 x 512 KiB = 16 MiB, README "Sync
// memory"). The other half is for what those limits leave out: the buffers
// of up to 200 sockets and pgx's read buffers. Measured: 17-18 MiB for the
// wave, about 11 MiB for 32 joins of 8 MiB snapshots, about 1 MiB for one
// join of a 100 MiB log (#258).
func syncHeapBound() int64 {
	return 2 * int64(defaultSyncLimits.MaxJoins) * joinShare
}

// joinWave runs the reconnect wave on a new server and returns the peak
// heap growth. With bloat, every join holds that many bytes more from its
// opening state until its SYNC_DONE (a regression to test the bound with).
func joinWave(t *testing.T, bloat int) int64 {
	t.Helper()
	env := newTestEnv(t)
	limit := defaultSyncLimits.MaxJoinBytes
	c, _ := env.registered()
	const docs, users, sockets, size = 40, 8, 200, 1 << 20
	ids := make([]string, docs)
	for i := range ids {
		ids[i] = c.createDoc("Wave")["id"].(string)
	}
	// The wave is of many users; one user gets a quarter of the join slots.
	readers := linkReaders(t, env, ids, users)
	// Random bytes: TOAST would compress repeated ones to almost nothing.
	if _, err := env.srv.DB.Exec(context.Background(), `
		UPDATE documents SET snapshot = (
			SELECT string_agg(decode(md5(random()::text || g::text || id::text), 'hex'), ''::bytea)
			FROM generate_series(1, $2::int / 16) g)
		WHERE id = ANY($1::uuid[])`, ids, size); err != nil {
		t.Fatal(err)
	}
	if bloat > 0 {
		// Each document's state is one STATE message: one per join.
		var mu sync.Mutex
		var held [][]byte
		env.srv.hub.onWrite = func(f []byte) {
			mu.Lock()
			defer mu.Unlock()
			switch f[0] {
			case msgState:
				held = append(held, make([]byte, bloat))
			case msgSyncDone:
				if n := len(held); n > 0 {
					held[n-1] = nil
					held = held[:n-1]
				}
			}
		}
	}

	// The same server behind a listener with small send buffers.
	ts := slowServer(env)

	var done atomic.Int32
	errs := make(chan error, sockets)
	grew := heapGrowth(func() {
		var wg sync.WaitGroup
		for i := range sockets {
			wg.Go(func() {
				conn, err := dialSlow(env, ts.URL, readers[i%users], ids[i%docs])
				if err != nil {
					errs <- err
					return
				}
				time.Sleep(time.Second)
				if err := discardUntilSyncDone(conn); err != nil {
					errs <- err
					return
				}
				done.Add(1)
			})
		}
		wg.Wait()
	})
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	t.Logf("heap grew %d MiB; join limit %d MiB, %d MiB with the default join slots", grew>>20, limit>>20,
		int64(defaultSyncLimits.MaxJoins)*joinShare>>20)
	if n := done.Load(); n != sockets {
		t.Errorf("%d of %d sockets reached SYNC_DONE", n, sockets)
	}
	return grew
}

// dialSlow opens the sync socket of docID on the server at base as c, with
// a 16 KiB receive buffer.
func dialSlow(e *testEnv, base string, c *client, docID string) (*websocket.Conn, error) {
	dialer := &net.Dialer{}
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err == nil {
				err = conn.(*net.TCPConn).SetReadBuffer(16 << 10)
			}
			return conn, err
		},
	}}
	h := http.Header{}
	h.Set("Cookie", sessionCookie+"="+c.cookie())
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	url := "ws" + strings.TrimPrefix(base, "http") + "/api/documents/" + docID + "/ws"
	conn, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: hc, HTTPHeader: h})
	if err != nil {
		return nil, fmt.Errorf("dial: %w (response %v)", err, res)
	}
	conn.SetReadLimit(-1)
	e.t.Cleanup(func() { conn.CloseNow() }) //nolint:errcheck // test cleanup
	return conn, nil
}

// discardUntilSyncDone reads frames without keeping them until SYNC_DONE.
func discardUntilSyncDone(conn *websocket.Conn) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	head := make([]byte, 1)
	for {
		_, r, err := conn.Reader(ctx)
		if err != nil {
			return err
		}
		if _, err := io.ReadFull(r, head); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		if head[0] == msgSyncDone {
			return nil
		}
	}
}
