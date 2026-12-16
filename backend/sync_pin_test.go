package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Values compacted while a join streams them (#247).

// readSyncOrErr is readSync that returns the error of a dropped connection
// instead of failing the test.
func (w *wsClient) readSyncOrErr() ([]seqMsg, uint64, error) {
	var states []seqMsg
	for {
		f, err := w.tryRead()
		if err != nil {
			return states, 0, err
		}
		switch f[0] {
		case msgState:
			states = append(states, seqMsg{binary.BigEndian.Uint64(f[1:9]), string(f[9:])})
		case msgSyncDone:
			return states, binary.BigEndian.Uint64(f[1:9]), nil
		default:
			return states, 0, fmt.Errorf("during sync got frame type %d", f[0])
		}
	}
}

// #247: a large value (the snapshot, or a log row larger than a piece) is
// compacted through the protocol while a join has written part of it. The
// join must still finish the value and open the document, instead of being
// dropped mid-message and starting over on every reconnect.
func TestSyncJoinFinishesValueCompactedWhileStreaming(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("abcdefghij", 104858) // 1 MiB and 4 bytes: five pieces
	for _, tc := range []struct {
		name  string
		setup string
		// snapshotSeq is the document's snapshot seq: the first compaction
		// request comes at snapshotSeq + 3 (compactAfter 2).
		snapshotSeq uint64
	}{
		{"snapshot", `UPDATE documents SET snapshot = convert_to($2, 'UTF8'), snapshot_seq = 1, last_seq = 1 WHERE id = $1::uuid`, 1},
		{"large row", `WITH r AS (INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, convert_to($2, 'UTF8')))
			UPDATE documents SET last_seq = 1 WHERE id = $1::uuid`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env.srv.hub.compactAfter = 2
			c, _ := env.registered()
			id := c.createDoc("Compacted while streaming")["id"].(string)
			ctx := context.Background()
			if _, err := env.srv.DB.Exec(ctx, tc.setup, id, big); err != nil {
				t.Fatal(err)
			}
			held, hold := holdFirstState(env)
			joiner, res, err := env.dial(c, id)
			if err != nil {
				t.Fatalf("dial: %v (response %v)", err, res)
			}
			<-held
			// The joiner's writer holds the first piece of the value. A
			// writer joins after it, edits, and answers the compaction
			// request, which would replace the value being streamed.
			writer, _, _ := env.join(c, id)
			ask := tc.snapshotSeq + 3
			for seq := uint64(2); seq <= ask; seq++ {
				writer.write(uint32(seq), fmt.Sprint("u", seq))
			}
			writer.expectCompactRequest(ask)
			writer.send(compactFrame(ask, "S"))
			writer.write(uint32(ask+1), fmt.Sprint("u", ask+1)) // the COMPACT is handled before this ack
			close(hold)

			states, last, err := joiner.readSyncOrErr()
			if err != nil {
				n := 0
				for _, s := range states {
					n += len(s.data)
				}
				t.Fatalf("the join was dropped while it streamed a value compacted meanwhile (#247): %v; got %d bytes of the %d",
					err, n, len(big))
			}
			if len(states) == 0 || states[0].seq != 1 || states[0].data != big || last != 1 {
				var first seqMsg
				if len(states) > 0 {
					first = states[0]
				}
				t.Fatalf("the joiner got %d frames, the first of seq %d with %d bytes, SYNC_DONE %d; want the whole value (%d bytes) at seq 1, SYNC_DONE 1",
					len(states), first.seq, len(first.data), last, len(big))
			}
			// Once the join is done, the compaction goes ahead at the next
			// request (compactAfter rows after the deferred one).
			for seq := ask + 2; seq <= ask+3; seq++ {
				writer.write(uint32(seq), fmt.Sprint("u", seq))
			}
			writer.expectCompactRequest(ask + 3)
			writer.send(compactFrame(ask+3, "S2"))
			writer.write(uint32(ask+4), fmt.Sprint("u", ask+4))
			if d := loadStored(t, id); d.snapshot != "S2" || d.snapshotSeq != int64(ask+3) {
				t.Fatalf("after the join the compaction did not go ahead: snapshot %q at %d", d.snapshot, d.snapshotSeq)
			}
		})
	}
}

// #247: a pin defers a compaction only boundedly. While deferred, the
// request stays outstanding, so the next writer is asked compactAfter rows
// later, not at every update; past joinPinRows x compactAfter rows after
// the snapshot the compaction goes ahead anyway; an expired pin defers
// nothing.
func TestSyncCompactionWaitsForPinBoundedly(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.hub.compactAfter = 2
	c, _ := env.registered()
	id := c.createDoc("Pinned")["id"].(string)
	ctx := context.Background()
	// A join that streams the (empty) snapshot at seq 0 and never ends.
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO join_pins (doc_id, seq, until) VALUES ($1::uuid, 0, now() + interval '1 hour')`, id); err != nil {
		t.Fatal(err)
	}
	w, _, _ := env.join(c, id)
	compactAt := func(seq uint64) storedDoc {
		t.Helper()
		w.expectCompactRequest(seq)
		w.send(compactFrame(seq, fmt.Sprint("S", seq)))
		w.write(uint32(seq+1), fmt.Sprint("u", seq+1))
		return loadStored(t, id)
	}
	next := uint64(1)
	writeUpTo := func(last uint64) {
		t.Helper()
		for ; next <= last; next++ {
			w.write(uint32(next), fmt.Sprint("u", next))
		}
		next = last + 2 // compactAt writes last+1
	}
	limit := uint64(joinPinRows) * 2
	for ask := uint64(3); ask <= limit; ask += 3 {
		writeUpTo(ask)
		if d := compactAt(ask); d.snapshotSeq != 0 {
			t.Fatalf("compacted to %d while pinned, with %d rows after the snapshot (limit %d)", d.snapshotSeq, ask, limit)
		}
	}
	// 12 rows: past the limit of 10, the compaction goes ahead.
	writeUpTo(12)
	if d := compactAt(12); d.snapshotSeq != 12 {
		t.Fatalf("not compacted at 12 rows past a pin (limit %d): snapshot at %d", limit, d.snapshotSeq)
	}
	// An expired pin defers nothing.
	if _, err := env.srv.DB.Exec(ctx, `UPDATE join_pins SET seq = 12, until = now() - interval '1 second' WHERE doc_id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	writeUpTo(15)
	if d := compactAt(15); d.snapshotSeq != 15 {
		t.Fatalf("an expired pin deferred the compaction: snapshot at %d, want 15", d.snapshotSeq)
	}
}

// #256: the join's next row is larger than a piece, and it is compacted
// into a snapshot at exactly its seq after the join read the rows but
// before its first piece. The join must send that snapshot, not close the
// client with 1001 resync.
func TestSyncJoinLargeRowCompactedToItsSeq(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Compacted to the row")["id"].(string)
	ctx := context.Background()
	big := strings.Repeat("Z", joinPiece) + "end" // one piece and 3 bytes
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data)
		VALUES ($1::uuid, 1, 'a'), ($1::uuid, 2, convert_to($2, 'UTF8'))`, id, big); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET last_seq = 2 WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	held, hold := holdFirstState(env)
	joiner, res, err := env.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	<-held
	// A compaction to seq 2, not yet committed: the join reads row 2 as
	// the next row, then waits to pin it (the compaction holds the
	// document's row) until the compaction commits.
	tx, err := env.srv.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE documents SET snapshot = 'S2', snapshot_seq = 2 WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM doc_updates WHERE doc_id = $1::uuid AND seq <= 2`, id); err != nil {
		t.Fatal(err)
	}
	close(hold)
	waitUntilBlocking(t, env, pid)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	states, last, err := joiner.readSyncOrErr()
	if err != nil {
		t.Fatalf("the join ended with %v (code %d) instead of sending the snapshot at the large row's seq (#256)",
			err, websocket.CloseStatus(err))
	}
	if want := []seqMsg{{1, "a"}, {2, "S2"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 2 {
		t.Fatalf("the joiner got %v, SYNC_DONE %d; want %v, 2", states, last, want)
	}
}

// waitUntilBlocking waits until a statement waits for a lock that the
// database session pid holds.
func waitUntilBlocking(t *testing.T, env *testEnv, pid int) {
	t.Helper()
	for deadline := time.Now().Add(wsTimeout); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := env.srv.DB.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY (pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the join never waited for the compaction to commit")
		}
	}
}

// #357: a join that streams a pinned value yields its slot in the middle of
// the value and waits at the gate longer than its pin's lease. Its pin
// lapses and is deleted meanwhile (by another pin statement on the
// document, or the purge). When the join gets its slot back, it must take
// the pin again before it reads more of the value, so a compaction that
// comes while it streams the rest still waits for it. Here the lapse is
// made by hand while the join waits at the gate: one slot, a 0.5 s grace,
// a 4 MiB snapshot read at 256 KiB/s, and another user's join that holds
// the slot. The snapshot is that large because the socket buffers take in
// part of it: about 0.5 MiB on macOS, whatever sizes the test asks for, so
// the server was done with a 1 MiB one before the compaction (#375).
func TestSyncJoinRetakesPinThatLapsedAtTheGate(t *testing.T) {
	env := newTestEnv(t)
	l := defaultSyncLimits
	l.MaxJoins = 1
	env.srv.hub.setLimits(l)
	env.srv.hub.joinGrace = 500 * time.Millisecond
	env.srv.hub.compactAfter = 2
	ts := slowServer(env)
	slow, _ := env.registered()
	id := slow.createDoc("Lapsed at the gate")["id"].(string)
	big := strings.Repeat("abcdefghij", 419431) // 4 MiB and 6 bytes: 17 pieces
	execDB(t, env, `UPDATE documents SET snapshot = convert_to($2, 'UTF8'), snapshot_seq = 1, last_seq = 1
		WHERE id = $1::uuid`, id, big)
	held, hold := holdSlotWith(t, env, "PARK")

	conn, err := dialSlow(env, ts.URL, slow, id)
	if err != nil {
		t.Fatal(err)
	}
	var read atomic.Int32
	var got bytes.Buffer
	slowDone := make(chan error, 1)
	go func() { slowDone <- readAtRateInto(conn, 256<<10, &read, &got) }()
	time.Sleep(700 * time.Millisecond) // past the slow join's grace, in its snapshot
	other, _ := env.registered()
	parkID := other.createDoc("Holds the slot")["id"].(string)
	execDB(t, env, `WITH r AS (INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, 'PARK'))
		UPDATE documents SET last_seq = 1 WHERE id = $1::uuid`, parkID)
	if _, res, err := env.dial(other, parkID); err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	select {
	case <-held:
	case <-time.After(wsTimeout):
		t.Fatal("the slow join never gave its slot to the waiting join")
	}
	// The slow join waits at the gate in the middle of its snapshot.
	if n := docPins(t, env, id); n != 1 {
		t.Fatalf("%d pins on the document while its join waits at the gate mid-value, want 1; the test proves nothing", n)
	}
	// Its pin lapses there and is deleted.
	execDB(t, env, `UPDATE join_pins SET until = now() - interval '1 second' WHERE doc_id = $1::uuid`, id)
	execDB(t, env, `DELETE FROM join_pins WHERE doc_id = $1::uuid AND until < now()`, id)
	close(hold) // the slow join gets its slot back and goes on

	// A writer joins, edits, and answers the compaction request while the
	// slow join streams the rest of the snapshot.
	writer, _, _ := env.join(slow, id)
	for seq := uint64(2); seq <= 4; seq++ {
		writer.write(uint32(seq), fmt.Sprint("u", seq))
	}
	writer.expectCompactRequest(4)
	// The server's side of the slow join, not what its client has read: the
	// rest may already be in the socket buffers (#375). The other two joins
	// are over.
	if n := env.srv.hub.stats.joining.Load(); n != 1 {
		t.Fatalf("%d joins in progress right before the compaction, want the slow one; the test proves nothing", n)
	}
	writer.send(compactFrame(4, "S"))
	writer.write(5, "u5") // the COMPACT is handled before this ack
	if d := loadStored(t, id); d.snapshotSeq != 1 {
		t.Fatalf("the compaction went ahead (snapshot at %d) while a join streamed the snapshot it replaced: the join's pin lapsed at the gate and was not taken again (#357)",
			d.snapshotSeq)
	}
	expectSnapshotRead(t, slowDone, &got, big)
	if n := docPins(t, env, id); n != 0 {
		t.Fatalf("%d pins left after the join, want 0", n)
	}
}

// execDB runs one statement on the test database.
func execDB(t *testing.T, env *testEnv, sql string, args ...any) {
	t.Helper()
	if _, err := env.srv.DB.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// docPins counts the join pins on document id, expired or not.
func docPins(t *testing.T, env *testEnv, id string) int {
	t.Helper()
	var n int
	if err := env.srv.DB.QueryRow(context.Background(),
		`SELECT count(*) FROM join_pins WHERE doc_id = $1::uuid`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// holdSlotWith holds the writer of the join that writes a STATE frame
// with data, and so its slot, from held until hold is closed.
func holdSlotWith(t *testing.T, env *testEnv, data string) (held, hold chan struct{}) {
	t.Helper()
	held, hold = make(chan struct{}), make(chan struct{})
	env.srv.hub.onWrite = func(f []byte) {
		if f[0] == msgState && string(f[9:]) == data {
			close(held)
			<-hold
		}
	}
	return held, hold
}

// expectSnapshotRead waits for a slow join that reads into got to end,
// and checks that it read the snapshot want and SYNC_DONE.
func expectSnapshotRead(t *testing.T, done <-chan error, got *bytes.Buffer, want string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the slow join was dropped after %d bytes of the %d: %v", got.Len(), 9+len(want), err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the slow join did not finish")
	}
	b := got.Bytes()
	if len(b) != 9+len(want)+9 || b[0] != msgState || string(b[9:9+len(want)]) != want || b[9+len(want)] != msgSyncDone {
		t.Fatalf("the slow join read %d bytes, want the snapshot and SYNC_DONE, %d bytes", len(b), 9+len(want)+9)
	}
}

// #247, #357: renew keeps a pin with more than three quarters of its lease
// as it is, takes it again (with a new lease) once a quarter has passed or
// when it lapsed or was deleted, and reports errMoved, leaving no pin, when
// the value is gone; release deletes it.
func TestSyncJoinPinRenew(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Renewed")["id"].(string)
	execDB(t, env, `UPDATE documents SET snapshot = 'SNAP', snapshot_seq = 1, last_seq = 1 WHERE id = $1::uuid`, id)
	js := &joinStream{hub: env.srv.hub, docID: id}
	p, err := js.pinValue(snapshotValue, 1)
	if err != nil {
		t.Fatal(err)
	}
	// left is how many whole seconds the only pin on the document holds,
	// and its id.
	left := func() (secs, pinID int64) {
		t.Helper()
		if err := env.srv.DB.QueryRow(context.Background(), `SELECT extract(epoch FROM until - now())::bigint, id
			FROM join_pins WHERE doc_id = $1::uuid`, id).Scan(&secs, &pinID); err != nil {
			t.Fatal(err)
		}
		return secs, pinID
	}
	lease := int64(joinPinLease.Seconds())
	if secs, pinID := left(); secs < lease-5 || pinID != p.id {
		t.Fatalf("a new pin holds %d s (id %d, want %d), want about %d", secs, pinID, p.id, lease)
	}
	for _, step := range []struct {
		name, sql string
		retaken   bool
	}{
		{"fresh", ``, false},
		{"a quarter of the lease passed", `UPDATE join_pins SET until = now() + interval '80 seconds' WHERE doc_id = $1::uuid`, true},
		{"lapsed", `UPDATE join_pins SET until = now() - interval '1 second' WHERE doc_id = $1::uuid`, true},
		{"lapsed and deleted", `DELETE FROM join_pins WHERE doc_id = $1::uuid`, true},
	} {
		if step.sql != "" {
			execDB(t, env, step.sql, id)
		}
		old := p.id
		if err := p.renew(); err != nil {
			t.Fatalf("%s: renew: %v", step.name, err)
		}
		secs, pinID := left()
		if retaken := pinID != old; retaken != step.retaken || secs < lease*3/4 || pinID != p.id {
			t.Fatalf("%s: after renew the pin holds %d s, id %d (was %d, joinPin has %d); want it taken again: %v",
				step.name, secs, pinID, old, p.id, step.retaken)
		}
	}
	// The value is gone (compacted) while the pin lapsed.
	execDB(t, env, `UPDATE join_pins SET until = now() - interval '1 second' WHERE doc_id = $1::uuid`, id)
	execDB(t, env, `UPDATE documents SET snapshot = 'S2', snapshot_seq = 2 WHERE id = $1::uuid`, id)
	if err := p.renew(); !errors.Is(err, errMoved) {
		t.Fatalf("renew of a lapsed pin on a value that is gone = %v, want errMoved", err)
	}
	if n := docPins(t, env, id); n != 0 {
		t.Fatalf("%d pins left after renew found the value gone, want 0", n)
	}
	// release deletes a pin.
	if p, err = js.pinValue(snapshotValue, 2); err != nil {
		t.Fatal(err)
	}
	p.release()
	if n := docPins(t, env, id); n != 0 {
		t.Fatalf("%d pins left after release, want 0", n)
	}
}

// #247: a join whose socket dies in the middle of a pinned value deletes
// its pin; a permanent delete of the document deletes its pins.
func TestSyncJoinPinGoneWithSocketAndDocument(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Pinned then gone")["id"].(string)
	execDB(t, env, `UPDATE documents SET snapshot = convert_to($2, 'UTF8'), snapshot_seq = 1, last_seq = 1
		WHERE id = $1::uuid`, id, strings.Repeat("x", 2*joinPiece))
	held, hold := holdFirstState(env)
	joiner, res, err := env.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	<-held
	if n := docPins(t, env, id); n != 1 {
		t.Fatalf("%d pins while the join writes its first piece, want 1", n)
	}
	joiner.conn.CloseNow() //nolint:errcheck // the socket dies
	close(hold)
	for deadline := time.Now().Add(wsTimeout); docPins(t, env, id) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the pin of a join whose socket died was not deleted")
		}
	}
	execDB(t, env, `INSERT INTO join_pins (doc_id, seq, until) VALUES ($1::uuid, 1, now() + interval '1 hour')`, id)
	if r := c.do("DELETE", "/api/documents/"+id+"?permanent=1", nil); r.Code != http.StatusNoContent {
		t.Fatalf("permanent delete = %d %s, want 204", r.Code, r.Raw)
	}
	if n := docPins(t, env, id); n != 0 {
		t.Fatalf("%d pins left after the document was deleted, want 0", n)
	}
}
