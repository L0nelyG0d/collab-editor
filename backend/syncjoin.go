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
// (#225). Its slot it holds until SYNC_DONE is written, at most until its
// deadline: joinGrace plus its size at joinMinRate; a client slower than
// that is dropped (#225).

const (
	// joinGrace is the deadline of an empty document's state, as long as
	// one write may take (syncWriteTimeout).
	joinGrace = syncWriteTimeout
	// joinMinRate, 128 KiB/s (about 1 Mbit/s), is the slowest a client may
	// read its opening state: a 1 MiB document must open within 18 s, an
	// 8 MiB one within 74 s.
	joinMinRate = 128 << 10
)

// joinDeadline is when a join of size bytes, starting now, must be done.
func (h *hub) joinDeadline(size int64) time.Time {
	return time.Now().Add(h.joinGrace + time.Duration(float64(size)/float64(h.joinMinRate)*float64(time.Second)))
}

// joinPiece is the most opening-state bytes a join reads from the database
// at once: a batch of log rows, or one piece of a larger row or snapshot,
// sent as fragments of one WebSocket message. It is just under 256 KiB, so
// pgx reads it into a 256 KiB buffer (its buffers are powers of two).
const joinPiece = 256<<10 - 1<<10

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
	// deadline: the join is dropped when its SYNC_DONE is not written by
	// then.
	deadline time.Time
}

// errMoved: rows the join still had to send were compacted into a newer
// snapshot (by this room or another server process) before they were read.
var errMoved = errors.New("compacted while joining")

// errJoinStopped: the connection began to close; the join stops sending.
var errJoinStopped = errors.New("join stopped")

// errJoinAbort: the join cannot go on and a message is half written, or the
// socket failed; the connection is dropped without a close handshake.
var errJoinAbort = errors.New("join aborted")

// errJoinTooSlow: the join passed its deadline; the client is dropped.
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

// startJoin hands the opening state to the writer. Room goroutine only,
// before c joins the broadcast set, so every live frame queued after it is
// written after the state.
func (c *syncConn) startJoin(js *joinStream) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
	for {
		if c.stopping() {
			return errJoinStopped
		}
		if !time.Now().Before(js.deadline) {
			return errJoinTooSlow
		}
		var err error
		switch {
		case snap >= 0:
			err = c.sendLarge(js, snapshotPieceSQL, cursor, snap)
			snap = -1
		case cursor < js.lastSeq:
			cursor, err = c.sendRows(js, cursor)
		default:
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

// reserve takes one share of the join budget; it waits while the budget is
// taken by other joins' pieces.
func (js *joinStream) reserve() error {
	ctx, cancel := context.WithDeadline(js.hub.ctx, js.deadline)
	defer cancel()
	if err := js.gate.bytes.Acquire(ctx, joinShare); err != nil {
		if js.hub.ctx.Err() != nil {
			return errJoinStopped // shutting down
		}
		return errJoinTooSlow
	}
	return nil
}

// writeError is the error of a failed write: errJoinTooSlow when the
// deadline has passed.
func (js *joinStream) writeError() error {
	if !time.Now().Before(js.deadline) {
		return errJoinTooSlow
	}
	return errJoinAbort
}

// writeContext bounds a write of n bytes: the time one write may take
// (syncWriteTimeout) plus n at the minimum rate, and the join's deadline.
func (js *joinStream) writeContext(n int64) (context.Context, context.CancelFunc) {
	d := syncWriteTimeout + time.Duration(float64(n)/float64(js.hub.joinMinRate)*float64(time.Second))
	at := time.Now().Add(d)
	if js.deadline.Before(at) {
		at = js.deadline
	}
	return context.WithDeadline(context.Background(), at)
}

func (js *joinStream) unreserve() { js.gate.bytes.Release(joinShare) }

// sendRows sends the log rows after cursor that fit in one piece, or the
// next row alone, in pieces, when it is larger. It returns the new cursor;
// errMoved when the row after cursor is gone.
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
		return cursor + 1, c.sendLarge(js, rowPieceSQL, cursor+1, large)
	}
	defer js.unreserve()
	for i, f := range frames {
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

// sendLarge sends the value that query selects (the snapshot or one log
// row at seq, length bytes) as one STATE message, written in pieces of at
// most joinPiece bytes as they are read. errMoved when it is gone before
// the first piece; once part of the message is written, the join can only
// be aborted.
func (c *syncConn) sendLarge(js *joinStream, query string, seq, length int64) error {
	var w io.WriteCloser
	abort := func(err error) error {
		if w != nil && !errors.Is(err, errJoinAbort) {
			return errJoinAbort
		}
		return err
	}
	ctx, cancel := js.writeContext(length)
	defer cancel()
	for off := int64(0); off == 0 || off < length; off += joinPiece {
		if c.stopping() {
			return abort(errJoinStopped)
		}
		if err := js.reserve(); err != nil {
			return abort(err)
		}
		piece, ok, err := js.readPiece(query, seq, off, min(joinPiece, length-off))
		if err != nil || !ok {
			js.unreserve()
			if err != nil {
				return abort(err)
			}
			return abort(errMoved)
		}
		if w == nil {
			piece = seqFrame(msgState, uint64(seq), piece)
			if c.onWrite != nil {
				c.onWrite(piece)
			}
			if w, err = c.ws.Writer(ctx, websocket.MessageBinary); err != nil {
				js.unreserve()
				return js.writeError()
			}
		}
		_, err = w.Write(piece)
		js.unreserve()
		if err != nil {
			return js.writeError()
		}
	}
	if err := w.Close(); err != nil {
		return js.writeError()
	}
	return nil
}

// writeJoinFrame writes one frame of the opening state.
func (c *syncConn) writeJoinFrame(js *joinStream, f []byte) error {
	if c.onWrite != nil {
		c.onWrite(f)
	}
	ctx, cancel := js.writeContext(int64(len(f)))
	defer cancel()
	if err := c.ws.Write(ctx, websocket.MessageBinary, f); err != nil {
		return js.writeError()
	}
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
