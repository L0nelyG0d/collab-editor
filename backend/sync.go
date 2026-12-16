package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Sync protocol message types (plan.md, "Sync protocol"). Integers are
// big-endian; the server never decodes Yjs data.
const (
	msgState          byte = 0 // server: seq u64, update
	msgSyncDone       byte = 1 // server: last seq u64
	msgUpdate         byte = 2 // client: message id u32, update; server: seq u64, update
	msgAck            byte = 3 // server: message id u32, seq u64
	msgAwareness      byte = 4 // both: relayed, never stored
	msgCompactRequest byte = 5 // server: seq u64
	msgCompact        byte = 6 // client: seq u64, full state update
)

const (
	maxFrame        = 1 << 20 // any frame but COMPACT
	maxCompactFrame = 8 << 20
	// maxHeldAwareness bounds the AWARENESS frame kept for a join that waits
	// at the gate (#255); a client's own state is a few hundred bytes.
	maxHeldAwareness = 4 << 10
	// compactAfter: more log rows than this after the snapshot and one
	// writer is asked for a COMPACT.
	compactAfter = 200

	closeForbidden websocket.StatusCode = 4403 // write by a viewer, lost access
	closeNotFound  websocket.StatusCode = 4404 // document deleted
	// closeStorageFull: the owner's storage is full, the update was not stored.
	closeStorageFull websocket.StatusCode = 4422

	syncWriteTimeout = 10 * time.Second
	syncPingInterval = 30 * time.Second
	syncDBTimeout    = 10 * time.Second
)

// errRoleChanged: the caller's role changed between handshake and join, or
// a writer no longer has an editing role when its update is stored.
var errRoleChanged = errors.New("role changed")

// hub owns one room per document with connected clients.
type hub struct {
	db *pgxpool.Pool
	// ctx bounds the rooms' database work; cancelled by shutdown.
	ctx    context.Context
	cancel context.CancelFunc
	// onRoomClosed, if set, is called after a room stops (tests use it).
	onRoomClosed func(docID string)
	// onConnLeft is called after a joined connection leaves (tests only).
	onConnLeft func()
	// onFrame, if set, sees every client frame before it is handled (tests
	// use it to inject a panic inside a session).
	onFrame func(data []byte)
	// compactAfter is the compaction threshold (compactAfter; tests lower it).
	compactAfter int64
	// maxStorage is the limit of stored bytes per owner.
	maxStorage func() int64
	// logger returns the logger for room-wide events (nil: slog.Default).
	logger func() *slog.Logger
	// onWrite, if set, runs in a connection's writer before each frame is
	// written, with the first fragment of a STATE message written in pieces
	// (tests use it to hold a frame).
	onWrite func(frame []byte)

	// joinGrace is how long a join keeps its slot while other joins wait;
	// joinMinRate (bytes per second) sets how long one write of the
	// opening state may take (syncjoin.go; tests change them).
	joinGrace   time.Duration
	joinMinRate int64

	// Memory limits (synclimits.go), set before the first connection.
	joins       *joinGate
	maxQueued   int // bytes of live frames queued per connection
	closeWindow time.Duration

	// fan, when set, carries committed updates and awareness to the other
	// pods and theirs to this one (fanout.go, #184); nil: one pod. Set
	// before the first connection.
	fan fanout

	mu    sync.Mutex
	rooms map[string]*room
	stats *syncCounters
}

// syncCounters are the aggregates sync_stats logs (sync_stats.go, #191):
//   - open: accepted sockets, until syncSocket returns.
//   - joining: sockets whose join has not ended: waiting at the join gate,
//     loaded by the room, or streaming the opening state (syncjoin.go). A
//     join ends once, when SYNC_DONE is about to be written or when it
//     can no longer finish (its writer stopped).
//   - joined: sockets whose join reached SYNC_DONE and that are still in
//     their room's broadcast set. joining and joined never count the same
//     socket.
//   - queued: bytes of live frames in the connections' queues. The opening
//     state is not queued (the writer streams it under the join budget), so
//     it is not counted here.
//   - framesIn, framesOut: messages read and written since the last record;
//     framesOut counts every message of the opening state and SYNC_DONE too.
//   - remoteRows, catchUps: with fan-out (#184), rows another pod committed
//     that the rooms broadcast, and catch-ups from the database, since the
//     last record; remoteOverflows: rooms whose queue of items from other
//     pods overflowed and catch up instead (#354), since the last record;
//     remoteQueued: memory those items hold now (their data and the
//     queues' slots, #361).
//   - roleChecks: rooms that re-read the roles of their sockets because an
//     access change may have been missed (#185), since the last record.
type syncCounters struct {
	open, joined, joining, queued         atomic.Int64
	framesIn, framesOut                   atomic.Uint64
	remoteRows, catchUps, remoteOverflows atomic.Uint64
	remoteQueued                          atomic.Int64
	roleChecks                            atomic.Uint64
}

// joinPhase is where a connection stands in syncCounters.joining and
// joined. Guarded by syncConn.mu.
type joinPhase uint8

const (
	phaseNone        joinPhase = iota // in neither
	phaseJoining                      // counted in joining
	phaseJoined                       // counted in joined
	phaseLeftJoining                  // left the room while joining; still in joining until the join ends
)

func newHub(db *pgxpool.Pool) *hub {
	ctx, cancel := context.WithCancel(context.Background())
	h := &hub{db: db, ctx: ctx, cancel: cancel, compactAfter: compactAfter, rooms: map[string]*room{},
		joinGrace: joinGrace, joinMinRate: joinMinRate, stats: &syncCounters{}}
	h.setLimits(defaultSyncLimits)
	return h
}

// setLimits applies l; call it before the first connection.
func (h *hub) setLimits(l syncLimits) {
	h.joins = newJoinGate(l)
	h.maxQueued = l.MaxQueued
	h.closeWindow = l.CloseWindow
}

// room serialises everything that happens to one document: joins, updates,
// awareness and closes run one at a time on the room's goroutine, so every
// client sees the committed rows exactly once and in seq order.
type room struct {
	id   string
	hub  *hub
	refs int // guarded by hub.mu; the room lives while refs > 0

	inbox chan func()
	done  chan struct{}
	// remoteQ holds the items of other pods until the room takes them
	// (fanout.go, #354).
	remoteQ *remoteQueue

	// Owned by the room goroutine.
	conns map[*syncConn]struct{}
	gone  bool // the document was deleted
	// seq is the last row every joined connection has been sent. A higher
	// committed seq than expected means another server process wrote to the
	// document (another pod, or two pods overlapping during a rolling
	// deploy): with fan-out the room catches up from the database
	// (fanout.go), without it it resyncs. Meaningless while conns is empty.
	seq int64
	// asked is the connection with an unanswered COMPACT_REQUEST for
	// askedSeq, or nil.
	asked    *syncConn
	askedSeq int64
}

// acquire returns the room of docID with one more reference, creating it
// when create is set; nil if there is no room and create is false.
func (h *hub) acquire(docID string, create bool) *room {
	h.mu.Lock()
	defer h.mu.Unlock()
	rm := h.rooms[docID]
	if rm == nil {
		if !create {
			return nil
		}
		rm = &room{id: docID, hub: h, inbox: make(chan func()), done: make(chan struct{}), remoteQ: newRemoteQueue(), conns: map[*syncConn]struct{}{}}
		h.rooms[docID] = rm
		go rm.run()
	}
	rm.refs++
	return rm
}

// release drops a reference; the last one stops the room.
func (h *hub) release(rm *room) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if rm.refs--; rm.refs == 0 {
		delete(h.rooms, rm.id)
		close(rm.done)
	}
}

func (rm *room) run() {
	for {
		select {
		case f := <-rm.inbox:
			f()
		case <-rm.remoteQ.wake:
			rm.applyRemote()
		case <-rm.done:
			rm.closeRemote()
			if rm.hub.onRoomClosed != nil {
				rm.hub.onRoomClosed(rm.id)
			}
			return
		}
	}
}

// post runs f on the room goroutine and waits until it has started. The
// caller must hold a reference.
func (rm *room) post(f func()) { rm.inbox <- f }

// The REST handlers call the *Everywhere functions once an access change
// has committed: they close the affected connections of this pod and, with
// fan-out, announce the change, so every other pod closes its own with the
// same match (fanout.go, #185). The plain functions act on this pod only.

// closeDocEverywhere: closeDoc on every pod.
func (h *hub) closeDocEverywhere(docID string, code websocket.StatusCode, reason string) {
	h.closeDoc(docID, code, reason)
	h.publishAccess(fanoutItem{kind: fanCloseDoc, doc: docID, acc: &accessEvent{code: code}})
}

// closeUserUnlessRoleEverywhere: closeUserUnlessRole on every pod.
func (h *hub) closeUserUnlessRoleEverywhere(docID string, userID int64, keep, memberRole, reason string) {
	h.closeUserUnlessRole(docID, userID, keep, memberRole, reason)
	h.publishAccess(fanoutItem{kind: fanCloseUser, doc: docID, acc: &accessEvent{user: userID, keep: keep, memberRole: memberRole, reason: reason}})
}

// closeOnLinkChangeEverywhere: closeOnLinkChange on every pod.
func (h *hub) closeOnLinkChangeEverywhere(docID, linkRole string) {
	h.closeOnLinkChange(docID, linkRole)
	h.publishAccess(fanoutItem{kind: fanLink, doc: docID, acc: &accessEvent{link: linkRole}})
}

func (h *hub) publishAccess(it fanoutItem) {
	if h.fan != nil {
		h.fan.publishAccess(it)
	}
}

// closeDoc closes every connection to docID with code (for example when the
// document is deleted).
func (h *hub) closeDoc(docID string, code websocket.StatusCode, reason string) {
	h.closeConns(docID, matchAll, code, reason)
}

func matchAll(*syncConn) bool { return true }

// closeUserUnlessRole closes userID's connections to docID whose role is
// not keep, with 4403, after a role change, removal or ownership transfer;
// the client refetches the document and reconnects with its new role or
// leaves. Connections that keep their role stay open and take memberRole as
// their new membership role, so a later link change judges them by it.
func (h *hub) closeUserUnlessRole(docID string, userID int64, keep, memberRole, reason string) {
	h.closeConns(docID, matchUserUnlessRole(userID, keep, memberRole), closeForbidden, reason)
}

// matchUserUnlessRole is closeUserUnlessRole's match.
func matchUserUnlessRole(userID int64, keep, memberRole string) func(*syncConn) bool {
	return func(c *syncConn) bool {
		if c.userID != userID {
			return false
		}
		if c.role != keep {
			return true
		}
		c.memberRole = memberRole
		return false
	}
}

// closeOnLinkChange closes, with 4403, every connection whose effective role
// changes when the document's link role becomes linkRole ("" = restricted).
// The owner and members whose own role is higher stay connected.
func (h *hub) closeOnLinkChange(docID, linkRole string) {
	h.closeConns(docID, matchLinkChange(linkRole), closeForbidden, "access changed")
}

// matchLinkChange is closeOnLinkChange's match.
func matchLinkChange(linkRole string) func(*syncConn) bool {
	return func(c *syncConn) bool {
		return c.role != roleOwner && effectiveRole(c.memberRole, linkRole) != c.role
	}
}

// closeConns closes the joined connections to docID that match; match runs
// on the room goroutine, so it may update the connection it inspects. A
// connection still waiting to join re-reads its role when it joins, so a
// change committed before this call cannot be missed.
func (h *hub) closeConns(docID string, match func(*syncConn) bool, code websocket.StatusCode, reason string) {
	rm := h.acquire(docID, false)
	if rm == nil {
		return
	}
	rm.post(func() { rm.closeMatching(match, code, reason) })
	h.release(rm)
}

// closeMatching closes the joined connections that match with code; 4404
// marks the document gone. Room goroutine only.
func (rm *room) closeMatching(match func(*syncConn) bool, code websocket.StatusCode, reason string) {
	if code == closeNotFound {
		rm.gone = true
	}
	for c := range rm.conns {
		if match(c) {
			c.closeWith(code, reason)
			rm.drop(c)
		}
	}
}

// shutdown closes every connection with 1001 and then stops database work.
// The joined connections close in batches spread over the close window
// (closeSchedule), so their clients do not all reconnect to the other pods
// in the same instant; it returns when the last batch is closed. A
// connection that joins meanwhile is closed at the end.
func (h *hub) shutdown() {
	conns := h.joined()
	batchOf, at := closeSchedule(len(conns), h.closeWindow)
	batches := make([][]roomConn, len(at))
	for i, rc := range conns {
		batches[batchOf[i]] = append(batches[batchOf[i]], rc)
	}
	start := time.Now()
	for i, batch := range batches {
		time.Sleep(time.Until(start.Add(at[i])))
		for _, rc := range batch {
			h.closeConns(rc.docID, func(c *syncConn) bool { return c == rc.conn }, websocket.StatusGoingAway, "server shutting down")
		}
	}
	for _, id := range h.roomIDs() {
		h.closeDoc(id, websocket.StatusGoingAway, "server shutting down")
	}
	h.cancel()
}

type roomConn struct {
	docID string
	conn  *syncConn
}

func (h *hub) roomIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.rooms))
	for id := range h.rooms {
		ids = append(ids, id)
	}
	return ids
}

// joined lists the joined connections of every room.
func (h *hub) joined() []roomConn {
	var all []roomConn
	for _, id := range h.roomIDs() {
		rm := h.acquire(id, false)
		if rm == nil {
			continue
		}
		got := make(chan []roomConn, 1)
		rm.post(func() {
			list := make([]roomConn, 0, len(rm.conns))
			for c := range rm.conns {
				list = append(list, roomConn{id, c})
			}
			got <- list
		})
		all = append(all, <-got...)
		h.release(rm)
	}
	return all
}

// closeAll closes and forgets every connection. Room goroutine only.
func (rm *room) closeAll(code websocket.StatusCode, reason string) {
	for c := range rm.conns {
		c.closeWith(code, reason)
		rm.drop(c)
	}
}

// join checks the caller's role and hands c the opening state, which its
// writer streams from the database (syncjoin.go): the snapshot, the log up
// to the last seq read here, then SYNC_DONE. c then joins the broadcast
// set, so the live frames queued for it follow the state, and the
// AWARENESS it sent while it waited at the gate goes to the others. A role that
// changed since the handshake closes with 4403, and the membership role
// behind it is refreshed. Room goroutine only.
func (rm *room) join(c *syncConn) {
	aw := c.heldAwareness
	c.heldAwareness = nil
	if rm.gone {
		c.closeWith(closeNotFound, "document deleted")
		return
	}
	ctx, cancel := context.WithTimeout(rm.hub.ctx, syncDBTimeout)
	defer cancel()
	js := &joinStream{hub: rm.hub, gate: rm.hub.joins, docID: rm.id}
	var snapshotLen *int64
	var role *string
	var memberRole string
	err := rm.hub.db.QueryRow(ctx, `SELECT d.snapshot_seq, octet_length(d.snapshot), d.last_seq, `+roleSQL("$2")+`,
			COALESCE(m.role, '')
		FROM documents d LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = $2
		WHERE d.id = $1::uuid AND d.trashed_at IS NULL`, rm.id, c.userID).
		Scan(&js.snapshotSeq, &snapshotLen, &js.lastSeq, &role, &memberRole)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		rm.gone = true
		c.closeWith(closeNotFound, "document deleted")
		return
	case err != nil:
		c.log.Error("sync: load", slog.String("doc_id", rm.id), slog.Any("error", err))
		c.closeWith(websocket.StatusInternalError, "internal error")
		return
	case role == nil || *role != c.role:
		c.closeWith(closeForbidden, "access changed")
		return
	}
	c.memberRole = memberRole
	js.snapshotLen = -1
	if snapshotLen != nil {
		js.snapshotLen = *snapshotLen
	}
	if len(rm.conns) > 0 && js.lastSeq != rm.seq {
		// The others miss rows that c is about to be sent: with fan-out
		// they are sent them first.
		if rm.hub.fan == nil || js.lastSeq < rm.seq {
			rm.resync()
		} else {
			rm.catchUpOrResync(js.lastSeq + 1)
		}
	}
	rm.seq = js.lastSeq
	c.startJoin(js)
	rm.conns[c] = struct{}{}
	// The others see c at once and introduce themselves to it (#255).
	if aw != nil {
		rm.broadcast(c, aw)
		if rm.hub.fan != nil {
			rm.hub.fan.publishAwareness(rm.id, c, aw)
		}
	}
}

// update commits one client update, then acks it to the sender and
// broadcasts it to everyone else. Room goroutine only.
func (rm *room) update(c *syncConn, msgID uint32, data []byte) {
	if _, ok := rm.conns[c]; !ok {
		return // never joined, or already closed
	}
	ctx, cancel := context.WithTimeout(rm.hub.ctx, syncDBTimeout)
	defer cancel()
	seq, snapshotSeq, err := rm.storeUpdate(ctx, c.userID, data)
	switch {
	case errors.Is(err, errStorageFull):
		c.closeWith(closeStorageFull, "storage full")
		rm.drop(c)
		return
	case errors.Is(err, errRoleChanged):
		// Access was removed, possibly on another server that could not
		// close this connection: the update is not stored.
		c.closeWith(closeForbidden, "access changed")
		rm.drop(c)
		return
	case errors.Is(err, errNotFound):
		rm.gone = true
		rm.closeAll(closeNotFound, "document deleted")
		return
	case err != nil:
		// Not acked: the client keeps the update and sends it again after
		// reconnecting.
		c.log.Error("sync: store update", slog.String("doc_id", rm.id), slog.Any("error", err))
		c.closeWith(websocket.StatusInternalError, "internal error")
		rm.drop(c)
		return
	}
	if rm.hub.fan != nil {
		// Committed: the other pods hear of it even if this room resyncs.
		rm.hub.fan.publishUpdate(rm.id, seq, data)
	}
	if seq != rm.seq+1 {
		// Another server committed rows this room has not broadcast. With
		// fan-out they are sent first. Otherwise, or when that fails, the
		// update is stored but not acked: the sender finds it in the state
		// it gets after reconnecting.
		if rm.hub.fan == nil {
			rm.resync()
			return
		}
		if !rm.catchUpOrResync(seq) {
			return
		}
	}
	rm.seq = seq
	c.send(ackFrame(msgID, uint64(seq)))
	rm.broadcast(c, seqFrame(msgUpdate, uint64(seq), data))
	rm.maybeAskCompact(c, seq, snapshotSeq)
}

// storeUpdateSQL appends update $2 to document $1 for writer $3 when it fits
// the owner's storage limit $4, in one statement: one round trip and its own
// transaction (#180). Locks are taken in the order of lockUsage: the owner's
// account (own), then the document's row (doc), then the owner's counters
// (quota), whose lock also reads them as last committed. The writer must
// still have an editing role, read in the same statement, so a role removed
// on another server stops the next write. The result row says why nothing
// was written: no row when the document is gone; doc_owner differs from
// owner when a transfer committed after the owner was read.
var storeUpdateSQL = `WITH own AS (
	SELECT u.id FROM documents d JOIN users u ON u.id = d.owner_id
	WHERE d.id = $1::uuid
	FOR NO KEY UPDATE OF u
), doc AS (
	SELECT d.owner_id, d.trashed_at IS NULL AS live, ` + roleSQL("$3") + ` AS role
	FROM documents d CROSS JOIN own
	LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = $3
	WHERE d.id = $1::uuid
	FOR NO KEY UPDATE OF d
), quota AS (
	SELECT x.stored_bytes FROM user_usage x JOIN doc ON doc.owner_id = x.user_id JOIN own ON own.id = x.user_id
	FOR NO KEY UPDATE OF x
), upd AS (
	UPDATE documents d SET last_seq = d.last_seq + 1, updated_at = now()
	FROM doc, quota
	WHERE d.id = $1::uuid AND doc.live AND doc.role IN ('owner', 'editor')
		AND quota.stored_bytes + octet_length($2::bytea) <= $4
	RETURNING d.last_seq, d.snapshot_seq
), ins AS (
	INSERT INTO doc_updates (doc_id, seq, data) SELECT $1::uuid, last_seq, $2::bytea FROM upd
)
SELECT own.id, doc.owner_id, doc.live, doc.role, quota.stored_bytes, upd.last_seq, upd.snapshot_seq
FROM own LEFT JOIN doc ON true LEFT JOIN quota ON true LEFT JOIN upd ON true`

// storeUpdate appends data, written by user writer, to the document's log.
// The owner's account is locked first (see lockUsage), so writes in all of
// the owner's rooms, on any server, are checked one after another against
// the byte limit: the limit is never passed. errStorageFull when data does
// not fit, errRoleChanged when writer can no longer edit.
func (rm *room) storeUpdate(ctx context.Context, writer int64, data []byte) (seq, snapshotSeq int64, err error) {
	for range 3 { // the owner may change between reading and locking
		seq, snapshotSeq, err = rm.tryStoreUpdate(ctx, writer, data)
		if !errors.Is(err, errOwnerChanged) {
			return seq, snapshotSeq, err
		}
	}
	return 0, 0, err
}

func (rm *room) tryStoreUpdate(ctx context.Context, writer int64, data []byte) (int64, int64, error) {
	var owner int64
	var docOwner, stored, seq, snapshotSeq *int64
	var live *bool
	var role *string
	err := rm.hub.db.QueryRow(ctx, storeUpdateSQL, rm.id, data, writer, rm.hub.maxStorage()).
		Scan(&owner, &docOwner, &live, &role, &stored, &seq, &snapshotSeq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, 0, errNotFound
	case err != nil:
		return 0, 0, err
	case docOwner == nil || !*live:
		return 0, 0, errNotFound // deleted or trashed
	case *docOwner != owner:
		return 0, 0, errOwnerChanged
	case role == nil || (*role != roleOwner && *role != roleEditor):
		return 0, 0, errRoleChanged
	case seq != nil:
		return *seq, *snapshotSeq, nil
	case stored != nil && *stored+int64(len(data)) > rm.hub.maxStorage():
		return 0, 0, errStorageFull
	}
	return 0, 0, errors.New("live write not stored")
}

// resync closes every connection with 1001 because rows were committed by
// another server process and never reached this room. The clients reconnect
// and load the full state. Without this, a client that lacks those rows could
// be asked for the snapshot that replaces them. Room goroutine only.
func (rm *room) resync() {
	rm.hub.log().Warn("sync: rows written by another server, resyncing",
		slog.String("doc_id", rm.id), slog.Int("connections", len(rm.conns)))
	rm.closeAll(websocket.StatusGoingAway, "resync")
}

// maybeAskCompact sends COMPACT_REQUEST for lastSeq to writer (the client
// that just wrote, so a writer that is surely active) when more than
// compactAfter rows follow the snapshot. Only one request is outstanding; if
// it stays unanswered for another compactAfter rows, the current writer is
// asked instead. Room goroutine only.
func (rm *room) maybeAskCompact(writer *syncConn, lastSeq, snapshotSeq int64) {
	limit := rm.hub.compactAfter
	if lastSeq-snapshotSeq <= limit {
		return
	}
	if rm.asked != nil {
		if lastSeq-rm.askedSeq <= limit {
			return
		}
		rm.asked.compactSeq = 0 // that request is withdrawn
	}
	rm.asked, rm.askedSeq = writer, lastSeq
	writer.compactSeq = lastSeq
	writer.send(seqFrame(msgCompactRequest, uint64(lastSeq), nil))
}

// compact stores state as the snapshot at seq and deletes the log rows up to
// seq, in one transaction, but only when the server asked c for exactly this
// seq; anything else is ignored. Room goroutine only.
func (rm *room) compact(c *syncConn, seq int64, state []byte) {
	if _, ok := rm.conns[c]; !ok || c.compactSeq == 0 || seq != c.compactSeq {
		return
	}
	c.compactSeq = 0
	ctx, cancel := context.WithTimeout(rm.hub.ctx, syncDBTimeout)
	defer cancel()
	// A full state is normally smaller than the snapshot and rows up to seq
	// that it replaces; what it adds counts like an update. Refused, the log
	// simply stays. Deferred for a join that streams a value it would
	// remove (#247), the request stays outstanding, so the next writer is
	// asked only compactAfter rows later (maybeAskCompact).
	deferred := false
	err := pgx.BeginFunc(ctx, rm.hub.db, func(tx pgx.Tx) error {
		owner, used, err := lockDocumentOwner(ctx, tx, rm.id)
		if err != nil {
			return err
		}
		if deferred, err = compactionDeferred(ctx, tx, rm.id, seq, rm.hub.compactAfter); err != nil || deferred {
			return err
		}
		var replaced int64
		if err := tx.QueryRow(ctx, compactedBytesSQL, rm.id, seq).Scan(&replaced); err != nil {
			return err
		}
		if grow := int64(len(state)) - replaced; grow > 0 && used+grow > rm.hub.maxStorage() {
			return nil
		}
		tag, err := tx.Exec(ctx,
			"UPDATE documents SET snapshot = $2, snapshot_seq = $3 WHERE id = $1::uuid AND snapshot_seq < $3 AND owner_id = $4",
			rm.id, state, seq, owner)
		if err != nil || tag.RowsAffected() == 0 {
			return err // deleted, or already compacted further
		}
		_, err = tx.Exec(ctx, "DELETE FROM doc_updates WHERE doc_id = $1::uuid AND seq <= $2", rm.id, seq)
		return err
	})
	if rm.asked == c && !deferred {
		rm.asked = nil
	}
	if err != nil {
		// The log is intact; a later update asks again.
		c.log.Error("sync: compact", slog.String("doc_id", rm.id), slog.Int64("seq", seq), slog.Any("error", err))
	}
}

// broadcast sends frame to every joined connection except from. Room
// goroutine only.
func (rm *room) broadcast(from *syncConn, frame []byte) {
	for c := range rm.conns {
		if c != from {
			c.send(frame)
		}
	}
}

// leave forgets c. Room goroutine only.
func (rm *room) leave(c *syncConn) { rm.drop(c) }

// drop removes c from the room and withdraws a compaction request it holds.
// Room goroutine only.
func (rm *room) drop(c *syncConn) {
	if _, ok := rm.conns[c]; !ok {
		return
	}
	delete(rm.conns, c)
	c.leftRoom()
	if rm.hub.onConnLeft != nil {
		rm.hub.onConnLeft()
	}
	if rm.asked == c {
		rm.asked = nil
	}
}

func seqFrame(typ byte, seq uint64, data []byte) []byte {
	b := make([]byte, 9+len(data))
	b[0] = typ
	binary.BigEndian.PutUint64(b[1:9], seq)
	copy(b[9:], data)
	return b
}

func ackFrame(msgID uint32, seq uint64) []byte {
	b := make([]byte, 13)
	b[0] = msgAck
	binary.BigEndian.PutUint32(b[1:5], msgID)
	binary.BigEndian.PutUint64(b[5:13], seq)
	return b
}

type closeInfo struct {
	code   websocket.StatusCode
	reason string
}

// syncConn is one client connection. The room queues frames with send and
// never blocks; a writer goroutine drains the queue in order.
type syncConn struct {
	ws     *websocket.Conn
	userID int64
	role   string // effective role at the handshake; join checks it is still current
	// memberRole is the membership role behind role ("" for a link visitor),
	// so a change of the link role can tell whose effective role changes.
	// Kept current on the room goroutine (join, closeUserUnlessRole).
	memberRole string
	// canWrite follows role, which never changes on an open connection: a
	// connection whose effective role changes is closed instead.
	canWrite bool
	// compactSeq is the seq this connection was asked to compact at, or 0.
	// Room goroutine only.
	compactSeq int64
	// heldAwareness is the latest AWARENESS frame sent before c joined the
	// room, at most maxHeldAwareness bytes, relayed when it joins (#255).
	// Room goroutine only.
	heldAwareness []byte
	// log carries the IDs of the request that opened the connection.
	log   *slog.Logger
	stats *syncCounters

	// maxQueued bounds queued, the bytes of live frames not yet written; a
	// client that falls further behind is dropped and resyncs on reconnect.
	maxQueued int
	// onWrite: see hub.onWrite.
	onWrite func(frame []byte)

	mu      sync.Mutex
	queue   [][]byte
	queued  int // also counted in stats.queued until written or discarded
	closing *closeInfo
	dead    bool
	wake    chan struct{} // capacity 1
	// phase is where c stands in stats.joining and stats.joined.
	phase joinPhase
	// ticket admitted the join; released once SYNC_DONE is written or the
	// connection ends.
	ticket *joinTicket
	// join is the opening state the writer still has to stream.
	join *joinStream
	// stop ends when the connection begins to close (closeWith), is
	// dropped, or its writer ends; a join waiting at the gate stops then.
	stop       context.Context
	cancelStop context.CancelFunc
}

func newSyncConn(ws *websocket.Conn, userID int64, role, memberRole string) *syncConn {
	stop, cancelStop := context.WithCancel(context.Background())
	return &syncConn{ws: ws, userID: userID, role: role, memberRole: memberRole, canWrite: role != roleViewer,
		maxQueued: defaultSyncLimits.MaxQueued, wake: make(chan struct{}, 1), log: slog.Default(),
		stop: stop, cancelStop: cancelStop, stats: &syncCounters{}}
}

// setTicket records the join's admission. The writer releases it, or
// syncSocket when the writer stopped first.
func (c *syncConn) setTicket(t *joinTicket) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ticket = t
}

// releaseTicket returns the join's slot, if it holds it.
func (c *syncConn) releaseTicket() {
	c.mu.Lock()
	t := c.ticket
	c.ticket = nil
	c.mu.Unlock()
	if t != nil {
		t.release()
	}
}

func (c *syncConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// send queues a frame. A client too far behind is dropped.
func (c *syncConn) send(frame []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing != nil || c.dead {
		return
	}
	if c.queued+len(frame) > c.maxQueued {
		c.dead = true
		c.cancelStop()
		c.ws.CloseNow() //nolint:errcheck // dropping a stuck client
		return
	}
	c.queue = append(c.queue, frame)
	c.queued += len(frame)
	c.stats.queued.Add(int64(len(frame)))
	c.signal()
}

// discard runs when the writer ends: nothing is written any more, so the
// queued frames are dropped from the counters, and a join not yet ended
// can no longer finish.
func (c *syncConn) discard() {
	c.mu.Lock()
	c.dead = true
	queued := c.queued
	c.queue, c.queued = nil, 0
	c.mu.Unlock()
	c.stats.queued.Add(-int64(queued))
	c.endJoin(false)
}

// beginJoin counts c as joining; syncSocket calls it before the join waits
// at the gate.
func (c *syncConn) beginJoin() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phase = phaseJoining
	c.stats.joining.Add(1)
}

// endJoin ends c's join in the counters, once: ok when SYNC_DONE is about
// to be written, which counts c as joined unless it already left its room.
func (c *syncConn) endJoin(ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.phase {
	case phaseJoining:
		c.stats.joining.Add(-1)
		c.phase = phaseNone
		if ok {
			c.stats.joined.Add(1)
			c.phase = phaseJoined
		}
	case phaseLeftJoining:
		c.stats.joining.Add(-1)
		c.phase = phaseNone
	}
}

// leftRoom records that c left its room's broadcast set (drop). A join
// still streaming stays counted in joining until it ends.
func (c *syncConn) leftRoom() {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.phase {
	case phaseJoined:
		c.stats.joined.Add(-1)
		c.phase = phaseNone
	case phaseJoining:
		c.phase = phaseLeftJoining
	}
}

// closeWith closes the connection with code after the queued frames are
// written. The first call wins.
func (c *syncConn) closeWith(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing == nil {
		c.closing = &closeInfo{code, reason}
	}
	c.cancelStop()
	c.signal()
}

// writeLoop writes the opening state, then the queued frames, until the
// connection is closed. Writing SYNC_DONE ends the join, and so does the
// end of the connection.
func (c *syncConn) writeLoop() {
	defer c.releaseTicket()
	defer c.cancelStop()
	defer c.discard()
	for range c.wake {
		if js := c.takeJoin(); js != nil && !c.finishJoin(js) {
			return
		}
		c.mu.Lock()
		frames, closing, dead, queued := c.queue, c.closing, c.dead, c.queued
		c.queue, c.queued = nil, 0
		c.mu.Unlock()
		c.stats.queued.Add(-int64(queued))
		if dead {
			return
		}
		for i, f := range frames {
			if c.onWrite != nil {
				c.onWrite(f)
			}
			ctx, cancel := context.WithTimeout(context.Background(), syncWriteTimeout)
			err := c.ws.Write(ctx, websocket.MessageBinary, f)
			cancel()
			if err != nil {
				c.ws.CloseNow() //nolint:errcheck // the connection is broken
				return
			}
			frames[i] = nil
			c.stats.framesOut.Add(1)
		}
		if closing != nil {
			c.ws.Close(closing.code, closing.reason) //nolint:errcheck // best effort
			return
		}
	}
}

// finishJoin streams js and ends the join; false when the connection was
// dropped.
func (c *syncConn) finishJoin(js *joinStream) bool {
	err := c.streamJoin(js)
	var ce *joinCloseError
	switch {
	case err == nil:
		c.releaseTicket()
	case errors.Is(err, errJoinStopped):
	case errors.As(err, &ce):
		c.closeWith(ce.code, ce.reason)
	case errors.Is(err, errJoinTooSlow):
		c.log.Warn("sync: join too slow, dropped", slog.String("doc_id", js.docID))
		c.ws.CloseNow() //nolint:errcheck // the client reads the state too slowly
		return false
	case errors.Is(err, errJoinAbort):
		c.ws.CloseNow() //nolint:errcheck // the socket failed or a message is half written
		return false
	default:
		c.log.Error("sync: load", slog.String("doc_id", js.docID), slog.Any("error", err))
		c.closeWith(websocket.StatusInternalError, "internal error")
	}
	return true
}

// pingLoop detects dead peers until ctx ends.
func (c *syncConn) pingLoop(ctx context.Context) {
	t := time.NewTicker(syncPingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, syncWriteTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				c.ws.CloseNow() //nolint:errcheck // the peer is gone
				return
			}
		}
	}
}

// syncSocket handles GET /api/documents/{id}/ws (behind requireAuth).
func (s *Server) syncSocket(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "foreign origin")
		return
	}
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	// The origin was checked above with the same rule as every other write.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return // Accept has answered
	}
	ws.SetReadLimit(maxCompactFrame)
	c := newSyncConn(ws, userFrom(r.Context()).ID, d.Role, d.memberRole)
	c.stats = s.hub.stats
	c.log = requestLogger(r.Context())
	c.maxQueued, c.onWrite = s.hub.maxQueued, s.hub.onWrite
	// Counted as joining from here; the writer ends the join at the latest
	// when it stops, and this function waits for that.
	c.beginJoin()

	writerDone := make(chan struct{})
	go func() {
		c.writeLoop()
		close(writerDone)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.pingLoop(ctx)

	// Everything acquired below is released by defers, so a panic in the
	// session (re-panicked by logRequests, which does not close a hijacked
	// connection) still leaves the room, stops the writer and closes the
	// socket. Defers run in reverse: leave, release, then close.
	code, reason := websocket.StatusInternalError, "internal error"
	defer func() {
		c.closeWith(code, reason)
		<-writerDone
		c.releaseTicket() // the writer may have stopped before the join
		ws.CloseNow()     //nolint:errcheck // make sure the socket is released
		s.hub.stats.open.Add(-1)
	}()
	s.hub.stats.open.Add(1)
	rm := s.hub.acquire(d.ID, true)
	defer s.hub.release(rm)
	// The join waits for the hub's join gate while frames are read, so a
	// client that leaves stops waiting. It is posted before leave below.
	admitCtx, stopAdmit := context.WithCancel(s.hub.ctx)
	admitted := make(chan struct{})
	go func() {
		defer close(admitted)
		s.hub.admitJoin(admitCtx, rm, c)
	}()
	defer rm.post(func() { rm.leave(c) })
	defer func() {
		stopAdmit()
		<-admitted
	}()
	code, reason = c.readLoop(ctx, rm)
}

// admitJoin waits for the join gate, then posts c's join to rm. When the
// hub shuts down first, c closes with 1001; when ctx ends otherwise, the
// client has left and nothing is posted.
func (h *hub) admitJoin(ctx context.Context, rm *room, c *syncConn) {
	t, err := h.joins.admit(ctx, c.userID)
	if err != nil {
		if h.ctx.Err() != nil {
			c.closeWith(websocket.StatusGoingAway, "server shutting down")
		}
		return
	}
	c.setTicket(t)
	rm.post(func() { rm.join(c) })
}

// readLoop handles client frames until the connection fails or the client
// breaks the protocol; it returns the close code to send.
func (c *syncConn) readLoop(ctx context.Context, rm *room) (websocket.StatusCode, string) {
	for {
		typ, data, err := c.ws.Read(ctx)
		if err != nil {
			return websocket.StatusNormalClosure, ""
		}
		c.stats.framesIn.Add(1)
		if typ != websocket.MessageBinary || len(data) == 0 {
			return websocket.StatusProtocolError, "expected a binary frame"
		}
		if data[0] != msgCompact && len(data) > maxFrame {
			return websocket.StatusMessageTooBig, "frame too large"
		}
		if rm.hub.onFrame != nil {
			rm.hub.onFrame(data)
		}
		if code, reason := c.handleFrame(rm, data); code != 0 {
			return code, reason
		}
	}
}

// handleFrame queues one client frame on the room; a non-zero code closes
// the connection with that code and reason.
func (c *syncConn) handleFrame(rm *room, data []byte) (websocket.StatusCode, string) {
	switch data[0] {
	case msgUpdate:
		if !c.canWrite {
			return closeForbidden, "viewers cannot edit"
		}
		if len(data) < 6 {
			return websocket.StatusProtocolError, "malformed UPDATE"
		}
		msgID := binary.BigEndian.Uint32(data[1:5])
		update := data[5:]
		rm.post(func() { rm.update(c, msgID, update) })
	case msgAwareness:
		if len(data) < 2 {
			return websocket.StatusProtocolError, "malformed AWARENESS"
		}
		rm.post(func() {
			if _, ok := rm.conns[c]; ok {
				rm.broadcast(c, data)
				if rm.hub.fan != nil {
					rm.hub.fan.publishAwareness(rm.id, c, data)
				}
				return
			}
			// Not joined yet (waiting at the gate): keep the latest state,
			// if small, for the join. A larger one is not kept, and neither
			// is the older state it replaces.
			c.heldAwareness = nil
			if len(data) <= maxHeldAwareness {
				c.heldAwareness = bytes.Clone(data)
			}
		})
	case msgCompact:
		if !c.canWrite {
			return closeForbidden, "viewers cannot edit"
		}
		if len(data) < 10 {
			return websocket.StatusProtocolError, "malformed COMPACT"
		}
		seq := int64(binary.BigEndian.Uint64(data[1:9]))
		state := data[9:]
		rm.post(func() { rm.compact(c, seq, state) })
	default:
		return websocket.StatusProtocolError, "unknown message type"
	}
	return 0, ""
}

// log returns the hub's logger.
func (h *hub) log() *slog.Logger {
	if h.logger != nil {
		return h.logger()
	}
	return slog.Default()
}
