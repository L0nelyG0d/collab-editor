package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// The opening state of a join is streamed from the database by the
// connection's writer, a piece at a time, instead of being loaded whole on
// the room goroutine (#226). A join holds at most joinShare bytes of the
// join budget, and that much memory, however large the document, so a
// join that reads slowly holds only its share and never the whole budget
// (#225). Its slot it holds until SYNC_DONE is written. A join that has
// held its slot for joinGrace and sees another join wait for a slot gives
// its slot up at its next log frame or fragment and queues again behind
// it (#237, #246), so a slow join delays the others by joinGrace plus the
// one write in progress: a fragment, writeTimeout(joinFragment), about
// 10.5 s, or a log frame of up to a whole piece, about 12 s; about 20 s at
// most.
// While no join waits it keeps its slot, so a slow client on an idle pod
// still opens its document (#238). A value larger than one piece is pinned
// while it streams (join_pins), so a compaction that would remove it waits
// for the join, up to joinPinRows times the compaction threshold (#247).
// Only a single write that is too slow drops the client (writeTimeout).

const (
	// joinGrace is how long a join keeps its slot while other joins wait
	// for one, before it yields at its next frame or fragment: the fixed part
	// of one write's timeout (syncWriteTimeout); a write of n bytes may
	// take that plus n at joinMinRate (writeTimeout).
	joinGrace = syncWriteTimeout
	// joinMinRate, 128 KiB/s (about 1 Mbit/s): one write of n bytes of the
	// opening state may take syncWriteTimeout plus n at this rate. Large
	// values are written in 64 KiB fragments (joinFragment), so a client
	// that reads a snapshot at 16 KiB/s still opens it; a log row of up to
	// a piece is one frame, with up to about 12 s.
	joinMinRate = 128 << 10
)

// writeTimeout is how long one write of n bytes of the opening state may
// take.
func (h *hub) writeTimeout(n int64) time.Duration {
	return syncWriteTimeout + time.Duration(float64(n)/float64(h.joinMinRate)*float64(time.Second))
}

// joinPiece is the most opening-state bytes a join reads from the database
// at once: a batch of log rows, or one piece of a larger row or snapshot,
// sent as fragments of one WebSocket message. It is just under 256 KiB, so
// pgx reads it into a 256 KiB buffer (its buffers are powers of two).
const joinPiece = 256<<10 - 1<<10

// joinFragment is the most bytes of a piece written as one WebSocket
// frame: a ping waits behind at most one fragment, so a slow reader still
// answers it in time (syncPingInterval), and each fragment has its own
// write timeout.
const joinFragment = 64 << 10

// joinShare is what a join reserves from the join budget while it holds a
// piece: the piece, the 9-byte headers of a batch's frames, and the
// driver's read buffer.
const joinShare = 2 * 256 << 10

// joinStream is the opening state one connection still has to be sent:
// the snapshot at snapshotSeq (snapshotLen bytes, -1 for none), then the
// log rows up to lastSeq, then SYNC_DONE. Read when the room joined it.
type joinStream struct {
	hub         *hub
	gate        *joinGate
	docID       string
	snapshotSeq int64
	snapshotLen int64
	lastSeq     int64
	// stop ends when the connection begins to close or the hub shuts down.
	stop context.Context
	// leaseEnd: from then on the join gives its slot to a join that waits
	// for one (yieldSlot).
	leaseEnd time.Time
}

// errMoved: rows the join still had to send were compacted into a newer
// snapshot (by this room or another server process) before they were read.
var errMoved = errors.New("compacted while joining")

// errJoinStopped: the connection began to close; the join stops sending.
var errJoinStopped = errors.New("join stopped")

// errJoinAbort: the join cannot go on and a message is half written, or the
// socket failed; the connection is dropped without a close handshake.
var errJoinAbort = errors.New("join aborted")

// errJoinTooSlow: one write of the state took too long; the client is
// dropped.
var errJoinTooSlow = fmt.Errorf("%w: too slow", errJoinAbort)

// joinCloseError ends the join by closing the connection with code.
type joinCloseError struct {
	code   websocket.StatusCode
	reason string
}

func (e *joinCloseError) Error() string { return e.reason }

// joinRowsSQL returns the log rows of document $1 after seq $2 up to $3, in
// order, as long as they fit in $4 bytes together, and the next row: data
// only for the rows that fit, so a row larger than $4 comes without its
// data (and is then read in pieces). octet_length does not detoast.
const joinRowsSQL = `SELECT seq, len, fits, CASE WHEN fits THEN data END FROM (
	SELECT seq, len, data, upto <= $4 AS fits, upto - len AS before FROM (
		SELECT seq, octet_length(data) AS len, data, sum(octet_length(data)) OVER (ORDER BY seq) AS upto
		FROM doc_updates WHERE doc_id = $1::uuid AND seq > $2 AND seq <= $3 ORDER BY seq LIMIT 4096
	) r
) w WHERE before < $4 ORDER BY seq`

// Pieces of a value too large for one read: bytes $3 (from 1) to $3+$4-1 of
// the snapshot at seq $2, or of log row $2. No row: it is gone (compacted
// or deleted).
const (
	snapshotPieceSQL = `SELECT substring(snapshot FROM $3 FOR $4) FROM documents
		WHERE id = $1::uuid AND snapshot_seq = $2 AND snapshot IS NOT NULL`
	rowPieceSQL = `SELECT substring(data FROM $3 FOR $4) FROM doc_updates WHERE doc_id = $1::uuid AND seq = $2`
)

// A value larger than one piece is pinned while it streams (#247): a
// join_pins row for its seq, which a compaction that would remove the value
// waits for (compactionDeferred).
const (
	// joinPinLease is how long a pin holds without being renewed. Before
	// each piece a join checks its pin and takes it again once a quarter
	// of the lease has passed (joinPin.renew). A pin lapses while its join
	// waits at the gate or for the budget longer than the rest of the
	// lease (#357), or when the pod is gone; so a join that makes no
	// progress defers compactions for at most a lease.
	joinPinLease = 2 * time.Minute
	// joinPinRows bounds how long pins defer a compaction, in rows: once
	// more than joinPinRows x compactAfter rows (1000) follow the snapshot,
	// the compaction goes ahead and a join still streaming the old value
	// is dropped, as before #247. So a slow or stalled reader cannot keep
	// the log growing toward its owner's storage limit.
	joinPinRows = 5
)

// pinSQL pins the value at seq $2 of document $1 for $3 seconds and
// returns the pin's id, or no row when the value is gone: the snapshot at
// $2 ($4 true) or log row $2, which exists while the snapshot is older. The
// document row is locked FOR SHARE, so a compaction in progress commits
// first (the value is then gone), or sees the pin (it locks the row before
// it reads the pins). It also deletes the document's expired pins and the
// pin $5 that this one replaces (0 for none), whether or not the value is
// still there.
const pinSQL = `WITH expired AS (DELETE FROM join_pins WHERE doc_id = $1::uuid AND (until < now() OR id = $5))
	INSERT INTO join_pins (doc_id, seq, until)
	SELECT d.id, $2, now() + make_interval(secs => $3) FROM documents d
	WHERE d.id = $1::uuid AND CASE WHEN $4 THEN d.snapshot_seq = $2 AND d.snapshot IS NOT NULL ELSE d.snapshot_seq < $2 END
	FOR SHARE OF d
	RETURNING id`

// compactPinnedSQL: a compaction of document $1 at seq $2 waits, because
// an unexpired pin holds a value it would remove (the snapshot, or a row
// up to $2), and no more than $3 rows follow the snapshot.
const compactPinnedSQL = `SELECT $2 - d.snapshot_seq <= $3 AND EXISTS (
		SELECT 1 FROM join_pins p WHERE p.doc_id = d.id AND p.seq <= $2 AND p.until > now())
	FROM documents d WHERE d.id = $1::uuid`

// compactionDeferred reports whether the compaction of docID at seq, in
// tx, must wait for a join that streams a value it would remove (#247). It
// first locks the document's row, in a statement of its own, so the pins
// it reads next include every pin taken before (pinSQL locks the row too).
// Lock order: after the owner's account (lockDocumentOwner).
func compactionDeferred(ctx context.Context, tx pgx.Tx, docID string, seq, compactAfter int64) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM documents WHERE id = $1::uuid FOR NO KEY UPDATE`, docID); err != nil {
		return false, err
	}
	var deferred bool
	err := tx.QueryRow(ctx, compactPinnedSQL, docID, seq, compactAfter*joinPinRows).Scan(&deferred)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // deleted: the compaction finds nothing to replace
	}
	return deferred, err
}

// largeValue is how a value larger than one read is pinned and read.
type largeValue struct {
	snapshot bool   // the snapshot; else a log row
	pieceSQL string // snapshotPieceSQL or rowPieceSQL
}

var (
	snapshotValue = largeValue{true, snapshotPieceSQL}
	rowValue      = largeValue{false, rowPieceSQL}
)

// joinPin is a join's pin on the value v at seq that it streams.
type joinPin struct {
	js  *joinStream
	v   largeValue
	seq int64
	id  int64
}

// pinValue pins the value v at seq for js; errMoved when it is gone.
func (js *joinStream) pinValue(v largeValue, seq int64) (*joinPin, error) {
	p := &joinPin{js: js, v: v, seq: seq}
	if err := p.take(); err != nil {
		return nil, err
	}
	return p, nil
}

// take pins the value, in place of the pin p held so far, if any;
// errMoved when the value is gone (the old pin is then deleted too).
func (p *joinPin) take() error {
	ctx, cancel := context.WithTimeout(p.js.hub.ctx, syncDBTimeout)
	defer cancel()
	err := p.js.hub.db.QueryRow(ctx, pinSQL, p.js.docID, p.seq, joinPinLease.Seconds(), p.v.snapshot, p.id).Scan(&p.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errMoved
	}
	return err
}

// pinFreshSQL: pin $1 still holds for more than $2 seconds. Database
// time, so it also sees a pin that lapsed or was deleted, whatever the
// pod's clock says.
const pinFreshSQL = `SELECT EXISTS (SELECT 1 FROM join_pins WHERE id = $1 AND until > now() + make_interval(secs => $2))`

// renew runs right before a piece is read: the pin must hold it. A pin
// with more than three quarters of its lease left is kept as it is.
// Otherwise it is taken again (take): renewed after a quarter of the
// lease, and also taken anew when it lapsed while the join waited at the
// gate or for the budget, and was deleted or let a compaction through
// (#357). errMoved when the value is gone meanwhile; mid-value the join
// is then dropped, as before #247. A nil pin (a value of one piece) has
// nothing to renew.
func (p *joinPin) renew() error {
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(p.js.hub.ctx, syncDBTimeout)
	defer cancel()
	var fresh bool
	if err := p.js.hub.db.QueryRow(ctx, pinFreshSQL, p.id, (joinPinLease * 3 / 4).Seconds()).Scan(&fresh); err != nil || fresh {
		return err
	}
	return p.take()
}

// release deletes the pin, also while the hub shuts down; if that fails,
// the pin expires.
func (p *joinPin) release() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.js.hub.ctx), syncDBTimeout)
	defer cancel()
	p.js.hub.db.Exec(ctx, `DELETE FROM join_pins WHERE id = $1`, p.id) //nolint:errcheck // it expires
}

// startJoin hands the opening state to the writer. Room goroutine only,
// before c joins the broadcast set, so every live frame queued after it is
// written after the state.
func (c *syncConn) startJoin(js *joinStream) {
	c.mu.Lock()
	defer c.mu.Unlock()
	js.stop = c.stop
	c.join = js
	c.signal()
}

func (c *syncConn) takeJoin() *joinStream {
	c.mu.Lock()
	defer c.mu.Unlock()
	js := c.join
	c.join = nil
	return js
}

func (c *syncConn) stopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closing != nil || c.dead
}

// streamJoin writes the opening state of js and its SYNC_DONE. Writer
// goroutine only.
func (c *syncConn) streamJoin(js *joinStream) error {
	cursor, snap := js.snapshotSeq, js.snapshotLen
	js.leaseEnd = time.Now().Add(js.hub.joinGrace)
	for {
		if c.stopping() {
			return errJoinStopped
		}
		if err := c.yieldSlot(js); err != nil {
			return err
		}
		var err error
		switch {
		case snap >= 0:
			err = c.sendLarge(js, snapshotValue, cursor, snap)
			snap = -1
		case cursor < js.lastSeq:
			cursor, err = c.sendRows(js, cursor)
		default:
			// Counted before the write, so a client that reads SYNC_DONE
			// finds itself joined in the next record.
			c.endJoin(true)
			return c.writeJoinFrame(js, seqFrame(msgSyncDone, uint64(js.lastSeq), nil))
		}
		if errors.Is(err, errMoved) {
			cursor, snap, err = js.newerSnapshot(cursor)
		}
		if err != nil {
			return err
		}
	}
}

// waitContext is for waiting at the gate: it ends when the connection
// begins to close or the hub shuts down.
func (js *joinStream) waitContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(js.hub.ctx)
	if js.stop != nil {
		stop := context.AfterFunc(js.stop, cancel)
		return ctx, func() { stop(); cancel() }
	}
	return ctx, cancel
}

// mustYield: the join has held its slot for its lease and another join
// waits for a slot, or for one of this user's.
func (js *joinStream) mustYield(user int64) bool {
	return !time.Now().Before(js.leaseEnd) && js.gate.contended(user)
}

// yieldSlot gives the join's slot to a waiting join once its lease is over
// (mustYield), then waits for a slot again, behind the joins already
// waiting, and starts a new lease. Writer goroutine only, holding no share
// of the budget. A shutdown meanwhile closes the connection with 1001.
func (c *syncConn) yieldSlot(js *joinStream) error {
	if !js.mustYield(c.userID) {
		return nil
	}
	c.releaseTicket()
	ctx, cancel := js.waitContext()
	defer cancel()
	t, err := js.gate.admit(ctx, c.userID)
	if err != nil {
		if js.hub.ctx.Err() != nil {
			c.closeWith(websocket.StatusGoingAway, "server shutting down")
		}
		return errJoinStopped
	}
	c.setTicket(t)
	js.leaseEnd = time.Now().Add(js.hub.joinGrace)
	return nil
}

// reserve takes one share of the join budget; it waits while the budget is
// taken by other joins' pieces, each written within its write timeout.
func (js *joinStream) reserve() error {
	ctx, cancel := js.waitContext()
	defer cancel()
	if err := js.gate.bytes.Acquire(ctx, joinShare); err != nil {
		return errJoinStopped // closing or shutting down
	}
	return nil
}

// joinWriteError is the error of a write under ctx: errJoinTooSlow when ctx
// ended (the write timed out).
func joinWriteError(ctx context.Context) error {
	if ctx.Err() != nil {
		return errJoinTooSlow
	}
	return errJoinAbort
}

func (js *joinStream) unreserve() { js.gate.bytes.Release(joinShare) }

// sendRows sends the log rows after cursor that fit in one piece, or the
// next row alone, in pieces, when it is larger. It returns the new cursor;
// errMoved, with cursor, when the row after cursor is gone.
func (c *syncConn) sendRows(js *joinStream, cursor int64) (int64, error) {
	if err := js.reserve(); err != nil {
		return cursor, err
	}
	frames, large, err := js.readRows(cursor)
	if err != nil || len(frames) == 0 {
		js.unreserve()
		switch {
		case err != nil:
			return cursor, err
		case large < 0:
			return cursor, errMoved
		}
		err := c.sendLarge(js, rowValue, cursor+1, large)
		if errors.Is(err, errMoved) {
			// Gone before its first piece: it may have been compacted
			// into a snapshot at exactly its seq (#256).
			return cursor, err
		}
		return cursor + 1, err
	}
	defer js.unreserve()
	for i, f := range frames {
		if i > 0 && js.mustYield(c.userID) {
			break // the rest is read again after yieldSlot
		}
		if err := c.writeJoinFrame(js, f); err != nil {
			return cursor, err
		}
		frames[i] = nil
		cursor++
	}
	return cursor, nil
}

// readRows reads the STATE frames of the rows after cursor that fit in one
// piece; when none fits, large is the size of the next row, or -1 when the
// row after cursor is missing.
func (js *joinStream) readRows(cursor int64) (frames [][]byte, large int64, err error) {
	ctx, cancel := context.WithTimeout(js.hub.ctx, syncDBTimeout)
	defer cancel()
	rows, err := js.hub.db.Query(ctx, joinRowsSQL, js.docID, cursor, js.lastSeq, joinPiece)
	if err != nil {
		return nil, -1, err
	}
	defer rows.Close()
	large = -1
	for next := cursor + 1; rows.Next(); next++ {
		var seq, n int64
		var fits bool
		var data pgtype.DriverBytes // valid until the next row: copied once, into the frame
		if err := rows.Scan(&seq, &n, &fits, &data); err != nil {
			return nil, -1, err
		}
		if seq != next {
			break // a gap: rows were compacted
		}
		if !fits {
			if len(frames) == 0 {
				large = n
			}
			break
		}
		frames = append(frames, seqFrame(msgState, uint64(seq), data))
	}
	rows.Close()
	return frames, large, rows.Err()
}

// readPiece reads count bytes from off of the value that query selects.
// ok is false when the value is gone.
func (js *joinStream) readPiece(query string, seq, off, count int64) (piece []byte, ok bool, err error) {
	ctx, cancel := context.WithTimeout(js.hub.ctx, syncDBTimeout)
	defer cancel()
	err = js.hub.db.QueryRow(ctx, query, js.docID, seq, off+1, count).Scan(&piece)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return piece, err == nil, err
}

// sendLarge sends the value v (the snapshot or one log row at seq, length
// bytes) as one STATE message, written in pieces of at most joinPiece bytes
// as they are read. A value of more than one piece is pinned first, so a
// compaction waits for it (#247). errMoved when it is gone before the
// first piece; once part of the message is written, the join can only be
// aborted (when the pin lapsed, or joinPinRows was passed). The join may
// yield its slot between fragments (#246): it then gives back its share
// and reads the rest of the piece again.
func (c *syncConn) sendLarge(js *joinStream, v largeValue, seq, length int64) error {
	var pin *joinPin
	if length > joinPiece {
		var err error
		if pin, err = js.pinValue(v, seq); err != nil {
			return err
		}
		defer pin.release()
	}
	mw := newMessageWriter(c, js)
	defer mw.cancel()
	abort := func(err error) error {
		if mw.w != nil && !errors.Is(err, errJoinAbort) {
			return errJoinAbort
		}
		return err
	}
	// Every turn writes at least one byte of the value, or the header of
	// an empty one, so the loop ends.
	for off, first := int64(0), true; first || off < length; first = false {
		if err := c.nextPiece(js, pin, off); err != nil {
			return abort(err)
		}
		piece, ok, err := js.readPiece(v.pieceSQL, seq, off, min(joinPiece, length-off))
		if err == nil && !ok {
			err = errMoved
		}
		var n int64
		if err == nil {
			n, err = mw.write(seq, piece)
		}
		js.unreserve()
		if err != nil {
			return abort(err)
		}
		off += n
	}
	if err := mw.timed(mw.w.Close, 0); err != nil {
		return err
	}
	c.stats.framesOut.Add(1)
	return nil
}

// nextPiece prepares the piece at off of a large value: the connection is
// not closing, the join yields its slot if it must (not before the first
// piece, whose header opens the message), takes a share of the budget,
// and then, after any wait, makes sure its pin, if any, still holds
// (#357).
func (c *syncConn) nextPiece(js *joinStream, pin *joinPin, off int64) error {
	if c.stopping() {
		return errJoinStopped
	}
	if off > 0 {
		if err := c.yieldSlot(js); err != nil {
			return err
		}
	}
	if err := js.reserve(); err != nil {
		return err
	}
	if err := pin.renew(); err != nil {
		js.unreserve()
		return err
	}
	return nil
}

// messageWriter writes one STATE message in fragments of at most
// joinFragment bytes, each within its write timeout. The message's writer
// keeps the context it was opened with, so a timer that runs only during
// a write cancels it.
type messageWriter struct {
	c      *syncConn
	js     *joinStream
	w      io.WriteCloser
	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer
}

func newMessageWriter(c *syncConn, js *joinStream) *messageWriter {
	mw := &messageWriter{c: c, js: js}
	mw.ctx, mw.cancel = context.WithCancel(context.Background())
	mw.timer = time.AfterFunc(time.Hour, mw.cancel)
	mw.timer.Stop()
	return mw
}

// timed runs the write f of n bytes within its write timeout.
func (mw *messageWriter) timed(f func() error, n int64) error {
	mw.timer.Reset(mw.js.hub.writeTimeout(n))
	err := f()
	if !mw.timer.Stop() || err != nil {
		return joinWriteError(mw.ctx)
	}
	return nil
}

// write writes the next piece of the value at seq; the first opens the
// message with its header. It stops before a fragment, after the first,
// when the join must yield its slot (#246), and returns how many bytes of
// the value it wrote; the caller reads the rest again.
func (mw *messageWriter) write(seq int64, piece []byte) (int64, error) {
	header := 0
	if mw.w == nil {
		header = -len(piece)
		piece = seqFrame(msgState, uint64(seq), piece)
		header += len(piece)
		if mw.c.onWrite != nil {
			mw.c.onWrite(piece)
		}
		open := func() (err error) {
			mw.w, err = mw.c.ws.Writer(mw.ctx, websocket.MessageBinary)
			return err
		}
		if err := mw.timed(open, 0); err != nil {
			return 0, err
		}
	}
	written := 0
	for written < len(piece) {
		if written > 0 && mw.js.mustYield(mw.c.userID) {
			break
		}
		f := piece[written:min(len(piece), written+joinFragment)]
		if err := mw.timed(func() error { _, err := mw.w.Write(f); return err }, int64(len(f))); err != nil {
			return 0, err
		}
		written += len(f)
	}
	return int64(written - header), nil
}

// writeJoinFrame writes one frame of the opening state.
func (c *syncConn) writeJoinFrame(js *joinStream, f []byte) error {
	if c.onWrite != nil {
		c.onWrite(f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), js.hub.writeTimeout(int64(len(f))))
	defer cancel()
	if err := c.ws.Write(ctx, websocket.MessageBinary, f); err != nil {
		return joinWriteError(ctx)
	}
	c.stats.framesOut.Add(1)
	return nil
}

// newerSnapshot is called when the rows after cursor are gone: they were
// compacted into a snapshot after cursor, which the join sends next and
// continues after. A document that is gone closes with 4404; anything else
// is a resync.
func (js *joinStream) newerSnapshot(cursor int64) (seq, length int64, err error) {
	ctx, cancel := context.WithTimeout(js.hub.ctx, syncDBTimeout)
	defer cancel()
	var n *int64
	err = js.hub.db.QueryRow(ctx,
		`SELECT snapshot_seq, octet_length(snapshot) FROM documents WHERE id = $1::uuid AND trashed_at IS NULL`,
		js.docID).Scan(&seq, &n)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, 0, &joinCloseError{closeNotFound, "document deleted"}
	case err != nil:
		return 0, 0, err
	case n == nil || seq <= cursor:
		return 0, 0, &joinCloseError{websocket.StatusGoingAway, "resync"}
	}
	return seq, *n, nil
}
