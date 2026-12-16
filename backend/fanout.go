package main

import (
	"context"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Cross-pod fan-out (#184, _docs/decisions/0001-capacity-100k.md). Rooms
// stay per pod; every pod tells the others what its rooms committed, and a
// room that hears of a row it has not broadcast reads it from doc_updates by
// seq. PostgreSQL is the only source of truth: a notification is a hint that
// may be lost, so a lost or late one only delays an update until the next
// hint, a catch-up after a listener reconnect, or an overflow.
//
// Publisher, one per pod: rooms hand it what they committed; every flush
// interval it sends what is pending as pg_notify calls in one transaction
// of its own with synchronous_commit off, never inside a write transaction
// (a committing NOTIFY takes a database-wide lock, so notifying commits run
// one at a time). Listener, one per pod: a dedicated session connection on
// DATABASE_LISTEN_URL (LISTEN does not work through PgBouncer in
// transaction mode) that hands each notification to a bounded inbox; a
// dispatcher appends the items to the local rooms' bounded queues without
// waiting for any room (#354). After every (re)connect and after an inbox
// overflow every room catches up from the database, and so does a room
// whose own queue overflows.
//
// Any session of the database may NOTIFY on the channel (PostgreSQL has no
// permission on channels), so a payload counts only when it is signed:
// HMAC-SHA256 with a key derived from JWT_SECRET, which every pod has and no
// database login does, over the version, the sending pod, the send time and
// the body. Another version, a missing or wrong signature, or a send time
// more than a minute away is ignored and counted (#356). A signed update is
// the bytes its pod stored at that seq, so rooms may broadcast it without
// reading it back.
//
// Access changes (#185): after a REST handler commits a change of who may
// open a document (member removed or role changed, link access, ownership
// transfer, deletion), it closes the affected sockets of its own pod and
// hands the change to the publisher; every other pod applies it to its room
// with the same matching function. These events are hints too: the
// database stays the authority, as every write re-reads its writer's role
// in its own statement (storeUpdateSQL, #180) and every join re-reads the
// role. An event that may have been missed (listener reconnect, inbox or
// room queue overflow, failed flush) makes the room re-read the role of
// each open socket in one query (recheckRoles) and close those that
// changed.

const (
	fanoutChannel = "collab_sync"
	// fanoutPayloadMax is the most bytes of one notification: PostgreSQL
	// refuses payloads of 8000 bytes or more. fanoutHeaderMax of them are
	// kept for the header.
	fanoutPayloadMax = 7900
	fanoutHeaderMax  = 128
	// fanoutVersion is the first header field. A payload of another version
	// is ignored, so pods of two versions heal by seq meanwhile.
	fanoutVersion = "2"
	// fanoutMaxAge: a payload sent longer ago than this (or this far in the
	// future: clock skew) is ignored, so an old one cannot be replayed.
	fanoutMaxAge = time.Minute
	// fanoutInlineMax: an update or awareness frame up to this size travels
	// in the notification (base64, a third larger); a larger update is sent
	// as a reference {doc, seq} and read from doc_updates. A larger
	// awareness frame is not sent to other pods.
	fanoutInlineMax = 2048
	// fanoutPendingMax bounds the inline bytes waiting for a flush; past it
	// further updates are sent as references (one per document).
	fanoutPendingMax = 1 << 20
	// fanoutInboxLen bounds the notifications received and not yet
	// dispatched, so their memory too: at most this many signed payloads of
	// at most fanoutPayloadMax bytes, 8 MiB (#361); past it they are
	// dropped and every room catches up.
	fanoutInboxLen = 1024
	// fanoutRoomQueueMax bounds the items queued for one room, and
	// fanoutQueuedMax the memory they hold for all rooms of a pod (their
	// data and the queues' slots, #361); past either the room's queue is
	// dropped and it catches up from the database (#354).
	fanoutRoomQueueMax = 256
	fanoutQueuedMax    = 8 << 20
	// fanoutIdlePing: a listener that heard nothing this long checks its
	// connection, so a silently dead connection is replaced.
	fanoutIdlePing = 30 * time.Second
	// fanoutRetryMin, fanoutRetryMax: the listener's reconnect backoff and
	// the publisher's pause after a failed flush.
	fanoutRetryMin = 100 * time.Millisecond
	fanoutRetryMax = 5 * time.Second
	// fanoutCatchUpMax: a room further behind than this many rows resyncs
	// (its clients rejoin) instead of catching up row by row.
	fanoutCatchUpMax = 4096

	// fanoutStopFlush bounds the last flush on a graceful shutdown (#355);
	// main.go waits for it within the shutdown timeout.
	fanoutStopFlush = 2 * time.Second
	// fanoutCheckEvery: how often a pod compares its rooms with
	// documents.last_seq (one query per pod), so a row whose notification
	// was lost (the publishing pod crashed inside its flush interval, a full
	// NOTIFY queue) still reaches the clients within this interval when
	// nothing else happens to the document (#355); it also samples
	// pg_notification_queue_usage() for sync_stats.
	fanoutCheckEvery = 5 * time.Second
	// fanoutCheckBatch: documents per query of that check.
	fanoutCheckBatch = 1000
	// fanoutQueueWarn: pg_notification_queue_usage() above which a pod
	// logs a warning (the README's alert threshold).
	fanoutQueueWarn = 0.5

	defaultFanoutFlush = 15 * time.Millisecond
)

// fanoutKind is the first byte of a payload line.
type fanoutKind byte

const (
	fanUpdate    fanoutKind = 'u' // doc, seq, update
	fanRef       fanoutKind = 'r' // doc, seq: read rows up to seq from doc_updates
	fanAwareness fanoutKind = 'a' // doc, awareness frame

	// Access changes (#185), applied by closeMatching on the room.
	fanCloseDoc  fanoutKind = 'd' // doc, close code: close every socket
	fanCloseUser fanoutKind = 'm' // doc, user, keep, member role, reason: closeUserUnlessRole
	fanLink      fanoutKind = 'l' // doc, link role ("-" restricted): closeOnLinkChange
	fanRecheck   fanoutKind = 'k' // doc: re-read the role of every socket (recheckRoles)
)

// fanoutAccessMax bounds the access lines waiting for a flush; past it a
// change is sent as a recheck of its document (one per document).
const fanoutAccessMax = 4096

// accessEvent is the content of an access item (#185).
type accessEvent struct {
	code             websocket.StatusCode // fanCloseDoc
	user             int64                // fanCloseUser
	keep, memberRole string               // fanCloseUser
	reason           string               // fanCloseUser: "role changed" or "access removed"
	link             string               // fanLink: "" for restricted
}

// accessEventSize is what one accessEvent holds, counted for a queued item.
var accessEventSize = int(reflect.TypeFor[accessEvent]().Size())

// accessReasons maps a close reason of closeUserUnlessRole to its token in
// a payload; a token outside it is not accepted.
var accessReasons = map[string]string{"role changed": "changed", "access removed": "removed"}

// roleToken writes a role ("" as "-") for a payload; parseRoleToken reads it
// back and refuses anything that is not a role.
func roleToken(role string) string {
	if role == "" {
		return "-"
	}
	return role
}

func parseRoleToken(s string) (string, bool) {
	switch s {
	case "-":
		return "", true
	case roleOwner, roleEditor, roleViewer:
		return s, true
	}
	return "", false
}

// accessLine is the payload line of an access item.
func accessLine(it fanoutItem) string {
	a := it.acc
	switch it.kind {
	case fanCloseDoc:
		return fmt.Sprintf("%c %s %d\n", it.kind, it.doc, a.code)
	case fanCloseUser:
		return fmt.Sprintf("%c %s %d %s %s %s\n", it.kind, it.doc, a.user, roleToken(a.keep), roleToken(a.memberRole), accessReasons[a.reason])
	case fanLink:
		return fmt.Sprintf("%c %s %s\n", it.kind, it.doc, roleToken(a.link))
	}
	return fmt.Sprintf("%c %s\n", fanRecheck, it.doc)
}

// errAccessLine: an access line that no pod of this version writes.
var errAccessLine = errors.New("malformed access line")

// accessDecoders parse the fields of an access line after its kind and
// doc, by kind, with the number of fields each takes.
var accessDecoders = map[fanoutKind]struct {
	fields int
	decode func(fields []string) (*accessEvent, error)
}{
	fanCloseDoc:  {1, decodeCloseDoc},
	fanCloseUser: {4, decodeCloseUser},
	fanLink:      {1, decodeLink},
	fanRecheck:   {0, func([]string) (*accessEvent, error) { return nil, nil }},
}

// decodeAccess parses the fields of an access line after its kind and doc.
func decodeAccess(kind fanoutKind, fields []string) (*accessEvent, error) {
	d, ok := accessDecoders[kind]
	if !ok || len(fields) != d.fields {
		return nil, errAccessLine
	}
	return d.decode(fields)
}

func decodeCloseDoc(fields []string) (*accessEvent, error) {
	code, err := strconv.Atoi(fields[0])
	if err != nil || code < 4000 || code > 4999 {
		return nil, errAccessLine
	}
	return &accessEvent{code: websocket.StatusCode(code)}, nil
}

func decodeCloseUser(fields []string) (*accessEvent, error) {
	user, err := strconv.ParseInt(fields[0], 10, 64)
	keep, ok1 := parseRoleToken(fields[1])
	member, ok2 := parseRoleToken(fields[2])
	reason := accessReason(fields[3])
	if err != nil || !ok1 || !ok2 || reason == "" {
		return nil, errAccessLine
	}
	return &accessEvent{user: user, keep: keep, memberRole: member, reason: reason}, nil
}

// accessReason is the close reason of token, or "" for an unknown one.
func accessReason(token string) string {
	for r, tok := range accessReasons {
		if tok == token {
			return r
		}
	}
	return ""
}

func decodeLink(fields []string) (*accessEvent, error) {
	link, ok := parseRoleToken(fields[0])
	if !ok || link == roleOwner {
		return nil, errAccessLine
	}
	return &accessEvent{link: link}, nil
}

// fanoutItem is one line of a notification.
type fanoutItem struct {
	kind fanoutKind
	doc  string
	seq  int64
	data []byte // update or whole awareness frame
	acc  *accessEvent
}

// fanout carries hints between the pods. Both methods never block and are
// called on a room goroutine.
type fanout interface {
	// publishUpdate announces that seq of docID, update, is committed.
	publishUpdate(docID string, seq int64, update []byte)
	// publishAwareness announces an awareness frame of client from; per
	// client only the last frame before a flush is sent.
	publishAwareness(docID string, from *syncConn, frame []byte)
	// publishAccess announces a committed access change (#185): it is of
	// kind fanCloseDoc, fanCloseUser or fanLink.
	publishAccess(it fanoutItem)
}

// fanoutSink receives the items of other pods (the hub implements it).
type fanoutSink interface {
	// deliver hands items to the local rooms, in order.
	deliver(items []fanoutItem)
	// catchUpAll makes every local room read what it may have missed:
	// after a (re)connect of the listener or an inbox overflow.
	catchUpAll()
	// roomIDs lists the documents with a room on this pod.
	roomIDs() []string
}

// fanoutCounters are logged by sync_stats (#191) while fan-out is on.
type fanoutCounters struct {
	published, notifies, flushErrors atomic.Uint64
	received, dropped, reconnects    atomic.Uint64
	rejected                         atomic.Uint64
	flushMaxMicros                   atomic.Int64
	// queueUsage: the last pg_notification_queue_usage(), as float64 bits,
	// read every fanoutCheckEvery; the queue is shared by every database of
	// the PostgreSQL server.
	queueUsage atomic.Uint64
}

// fanoutSettings: SYNC_FANOUT, SYNC_FANOUT_FLUSH and DATABASE_LISTEN_URL.
type fanoutSettings struct {
	Enabled   bool
	Flush     time.Duration
	ListenURL string
}

// fanoutSettingsFromEnv reads SYNC_FANOUT ("off", the default: one pod as
// before #184; "postgres": LISTEN/NOTIFY), SYNC_FANOUT_FLUSH (1ms to 1s,
// default 15ms) and DATABASE_LISTEN_URL (default databaseURL).
func fanoutSettingsFromEnv(getenv func(string) string, databaseURL string) (fanoutSettings, error) {
	s := fanoutSettings{Flush: defaultFanoutFlush, ListenURL: getenv("DATABASE_LISTEN_URL")}
	switch v := getenv("SYNC_FANOUT"); v {
	case "", "off":
	case "postgres":
		s.Enabled = true
	default:
		return s, fmt.Errorf("SYNC_FANOUT must be off or postgres, got %q", v)
	}
	if v := getenv("SYNC_FANOUT_FLUSH"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Millisecond || d > time.Second {
			return s, errors.New("SYNC_FANOUT_FLUSH must be a duration from 1ms to 1s, such as 15ms")
		}
		s.Flush = d
	}
	if s.ListenURL == "" {
		s.ListenURL = databaseURL
	}
	return s, nil
}

// awarenessKey: one client's awareness in one document.
type awarenessKey struct {
	doc  string
	from *syncConn
}

// pgFanout is the PostgreSQL LISTEN/NOTIFY fanout.
type pgFanout struct {
	pool      *pgxpool.Pool
	listenURL string
	channel   string
	origin    string // this pod's id; its own notifications are ignored
	flush     time.Duration
	sink      fanoutSink
	stats     fanoutCounters
	log       *slog.Logger

	mu        sync.Mutex
	lines     []string         // inline updates, in commit order
	lineBytes int              // bytes of lines
	refs      map[string]int64 // document -> highest seq sent as a reference
	awareness map[awarenessKey]string
	// access: access lines in commit order (#185); rechecks: documents whose
	// rooms re-read every socket's role, for access lines that did not fit
	// or whose flush failed.
	access   []string
	rechecks map[string]struct{}

	// idlePing, checkEvery: see fanoutIdlePing and fanoutCheckEvery (tests
	// shorten them).
	idlePing, checkEvery time.Duration

	// inbox: bodies of signed notifications, decoded by the dispatcher, so
	// it holds at most fanoutInboxLen payloads (#361).
	inbox chan string
	stale atomic.Bool   // every room must catch up
	poke  chan struct{} // wakes the dispatcher for stale; capacity 1

	// key signs and checks the payloads (fanoutKey); rejectLogged: when a
	// rejected payload was last logged (listener goroutine only).
	key          []byte
	rejectLogged time.Time

	// Tests: onReceive sees every payload not of this pod, before it is
	// checked, and drops it when it returns false; listenPID is the
	// listener's backend.
	onReceive func(payload string) bool
	listenPID atomic.Uint32
}

// newPGFanout: secret is the pods' shared secret (JWT_SECRET), from which
// the key that signs the payloads is derived.
func newPGFanout(pool *pgxpool.Pool, listenURL string, flush time.Duration, sink fanoutSink, secret []byte) *pgFanout {
	b := make([]byte, 8)
	if _, err := crand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return &pgFanout{pool: pool, listenURL: listenURL, channel: fanoutChannel, origin: hex.EncodeToString(b), key: fanoutKey(secret),
		flush: flush, sink: sink, log: slog.Default(), idlePing: fanoutIdlePing, checkEvery: fanoutCheckEvery, refs: map[string]int64{}, awareness: map[awarenessKey]string{},
		rechecks: map[string]struct{}{}, inbox: make(chan string, fanoutInboxLen), poke: make(chan struct{}, 1)}
}

// run publishes, listens, dispatches and checks until ctx ends; then it
// sends what is still pending (#355) and returns.
func (f *pgFanout) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); f.publishLoop(ctx) }()
	go func() { defer wg.Done(); f.listenLoop(ctx) }()
	go func() { defer wg.Done(); f.dispatchLoop(ctx) }()
	go func() { defer wg.Done(); f.checkLoop(ctx) }()
	wg.Wait()
}

// startFanout makes f h's fan-out and runs it on the hub's context, which
// the hub cancels after it has closed its last socket, so f's last flush
// announces every row the hub acked (#355). The channel is closed when f
// has stopped; main.go waits for it before closing the pool.
func startFanout(h *hub, f *pgFanout) <-chan struct{} {
	h.fan = f
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.run(h.ctx)
	}()
	return done
}

// startFanoutFromConfig starts the fan-out of s for h (nothing when it is
// off) and returns a function that waits, at most until ctx ends, for it
// to stop after the hub has shut down.
func startFanoutFromConfig(s fanoutSettings, pool *pgxpool.Pool, h *hub, secret []byte) (wait func(ctx context.Context)) {
	if !s.Enabled {
		return func(context.Context) {}
	}
	done := startFanout(h, newPGFanout(pool, s.ListenURL, s.Flush, h, secret))
	slog.Info("sync fanout", slog.String("mode", "postgres"), slog.Duration("flush", s.Flush))
	return func(ctx context.Context) {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

func (f *pgFanout) publishUpdate(docID string, seq int64, update []byte) {
	f.stats.published.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(update) > fanoutInlineMax || f.lineBytes > fanoutPendingMax {
		if seq > f.refs[docID] {
			f.refs[docID] = seq
		}
		return
	}
	line := fmt.Sprintf("%c %s %d %s\n", fanUpdate, docID, seq, base64.StdEncoding.EncodeToString(update))
	f.lines = append(f.lines, line)
	f.lineBytes += len(line)
}

func (f *pgFanout) publishAwareness(docID string, from *syncConn, frame []byte) {
	if len(frame) > fanoutInlineMax {
		return
	}
	line := fmt.Sprintf("%c %s %s\n", fanAwareness, docID, base64.StdEncoding.EncodeToString(frame))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.awareness[awarenessKey{docID, from}] = line
}

func (f *pgFanout) publishAccess(it fanoutItem) {
	f.stats.published.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.access) >= fanoutAccessMax {
		f.rechecks[it.doc] = struct{}{}
		return
	}
	f.access = append(f.access, accessLine(it))
}

// take empties the pending items into payloads of at most fanoutPayloadMax
// bytes, and returns, for requeue, the highest seq per document in them and
// the documents of their access items.
func (f *pgFanout) take() (payloads []string, seqs map[string]int64, accessDocs []string) {
	f.mu.Lock()
	lines, refs, aware, access, rechecks := f.lines, f.refs, f.awareness, f.access, f.rechecks
	if len(lines) == 0 && len(refs) == 0 && len(aware) == 0 && len(access) == 0 && len(rechecks) == 0 {
		f.mu.Unlock()
		return nil, nil, nil
	}
	f.lines, f.lineBytes, f.refs, f.awareness = nil, 0, map[string]int64{}, map[awarenessKey]string{}
	f.access, f.rechecks = nil, map[string]struct{}{}
	f.mu.Unlock()

	p := &payloadBuilder{f: f}
	// Access changes first: they close sockets, so they should not wait
	// behind updates.
	accessDocs = p.addAccess(access, rechecks)
	seqs = p.addUpdates(lines, refs)
	for _, line := range aware {
		p.add(line)
	}
	return p.done(), seqs, accessDocs
}

// payloadBuilder packs lines into sealed payloads of at most
// fanoutPayloadMax bytes.
type payloadBuilder struct {
	f        *pgFanout
	b        strings.Builder
	payloads []string
}

func (p *payloadBuilder) add(line string) {
	if p.b.Len() > 0 && p.b.Len()+len(line) > fanoutPayloadMax-fanoutHeaderMax {
		p.payloads = append(p.payloads, p.f.seal(p.b.String()))
		p.b.Reset()
	}
	p.b.WriteString(line)
}

func (p *payloadBuilder) done() []string {
	if p.b.Len() > 0 {
		p.payloads = append(p.payloads, p.f.seal(p.b.String()))
	}
	return p.payloads
}

// addAccess adds the access lines and the rechecks, and returns their
// documents.
func (p *payloadBuilder) addAccess(access []string, rechecks map[string]struct{}) (docs []string) {
	for _, line := range access {
		doc, _, _ := strings.Cut(line[2:], " ")
		docs = append(docs, strings.TrimSuffix(doc, "\n"))
		p.add(line)
	}
	for doc := range rechecks {
		docs = append(docs, doc)
		p.add(accessLine(fanoutItem{kind: fanRecheck, doc: doc}))
	}
	return docs
}

// addUpdates adds the inline updates and the references, and returns the
// highest seq per document in them.
func (p *payloadBuilder) addUpdates(lines []string, refs map[string]int64) map[string]int64 {
	seqs := map[string]int64{}
	for _, line := range lines {
		doc, rest, _ := strings.Cut(line[2:], " ")
		seqText, _, _ := strings.Cut(rest, " ")
		if seq, err := strconv.ParseInt(seqText, 10, 64); err == nil && seq > seqs[doc] {
			seqs[doc] = seq
		}
		p.add(line)
	}
	for doc, seq := range refs {
		if seq > seqs[doc] {
			seqs[doc] = seq
		}
		p.add(fmt.Sprintf("%c %s %d\n", fanRef, doc, seq))
	}
	return seqs
}

// fanoutKey derives the key that signs the payloads from the pods' shared
// secret (JWT_SECRET), separated from its use for sessions.
func fanoutKey(secret []byte) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("collab-editor sync fan-out v2")) //nolint:errcheck // hash writes do not fail
	return m.Sum(nil)
}

// fanoutMAC signs a payload's header fields and body.
func fanoutMAC(key []byte, origin, at, body string) string {
	m := hmac.New(sha256.New, key)
	for _, s := range []string{fanoutVersion, " ", origin, " ", at, "\n", body} {
		m.Write([]byte(s)) //nolint:errcheck // hash writes do not fail
	}
	return hex.EncodeToString(m.Sum(nil))
}

// seal puts the header "2 <origin> <unix ms> <hmac>" before body (#356).
func (f *pgFanout) seal(body string) string {
	at := strconv.FormatInt(time.Now().UnixMilli(), 10)
	return fanoutVersion + " " + f.origin + " " + at + " " + fanoutMAC(f.key, f.origin, at, body) + "\n" + body
}

// open checks a payload's header and returns its body: own is set for this
// pod's own payloads, ok for another pod's payload that is current and
// signed with the shared key. Anything else (another version, a payload
// from a session that is no pod, one replayed later) is not ok.
func (f *pgFanout) open(payload string) (body string, own, ok bool) {
	header, body, _ := strings.Cut(payload, "\n")
	fields := strings.Split(header, " ")
	if len(fields) != 4 || fields[0] != fanoutVersion {
		return "", false, false
	}
	if fields[1] == f.origin {
		return "", true, false
	}
	at, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return "", false, false
	}
	if age := time.Since(time.UnixMilli(at)); age > fanoutMaxAge || age < -fanoutMaxAge {
		return "", false, false
	}
	want := fanoutMAC(f.key, fields[1], fields[2], body)
	if !hmac.Equal([]byte(fields[3]), []byte(want)) {
		return "", false, false
	}
	return body, false, true
}

// requeue keeps what a failed flush did not send: updates as references,
// access changes as rechecks of their documents.
func (f *pgFanout) requeue(seqs map[string]int64, accessDocs []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for doc, seq := range seqs {
		if seq > f.refs[doc] {
			f.refs[doc] = seq
		}
	}
	for _, doc := range accessDocs {
		f.rechecks[doc] = struct{}{}
	}
}

// fanoutNotifySQL sends one payload; fanoutSyncOffSQL makes the commit not
// wait for the WAL flush, as the notification is no data of record.
const (
	fanoutSyncOffSQL = "SET LOCAL synchronous_commit = off"
	fanoutNotifySQL  = "SELECT pg_notify($1, $2)"
)

// notify sends payloads in one transaction of its own, in one round trip.
// The connection is released in a transaction only after an error, and the
// pool then closes it.
func (f *pgFanout) notify(ctx context.Context, payloads []string) error {
	b := &pgx.Batch{}
	b.Queue("BEGIN")
	b.Queue(fanoutSyncOffSQL)
	for _, p := range payloads {
		b.Queue(fanoutNotifySQL, f.channel, p)
	}
	b.Queue("COMMIT")
	return f.pool.SendBatch(ctx, b).Close()
}

func (f *pgFanout) publishLoop(ctx context.Context) {
	t := time.NewTicker(f.flush)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			// Shutdown: the hub has closed its sockets, so nothing more is
			// committed here; send what was committed since the last flush
			// (#355), on a context of its own.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fanoutStopFlush)
			err := f.flushPending(sctx)
			cancel()
			if err != nil {
				f.log.Warn("sync fanout: last notify before shutdown failed; other pods read those rows on their next check",
					slog.String("error", migrateErrorSummary(err)))
			}
			return
		case <-t.C:
		}
		err := f.flushPending(ctx)
		if err == nil {
			failing = false
			continue
		}
		if !failing && ctx.Err() == nil {
			f.log.Warn("sync fanout: notify failed, retrying", slog.String("error", migrateErrorSummary(err)))
		}
		failing = true
		sleepCtx(ctx, time.Second)
	}
}

// flushPending sends what is pending; on failure it is kept as references
// for the next flush.
func (f *pgFanout) flushPending(ctx context.Context) error {
	payloads, seqs, accessDocs := f.take()
	if len(payloads) == 0 {
		return nil
	}
	start := time.Now()
	nctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
	err := f.notify(nctx, payloads)
	cancel()
	if err != nil {
		f.requeue(seqs, accessDocs)
		f.stats.flushErrors.Add(1)
		return err
	}
	f.stats.notifies.Add(uint64(len(payloads)))
	took := time.Since(start).Microseconds()
	for {
		old := f.stats.flushMaxMicros.Load()
		if took <= old || f.stats.flushMaxMicros.CompareAndSwap(old, took) {
			return nil
		}
	}
}

// fanoutCheckSQL reads the last seq of live documents.
const fanoutCheckSQL = `SELECT id::text, last_seq FROM documents WHERE id = ANY($1::uuid[]) AND trashed_at IS NULL`

// checkLoop: see fanoutCheckEvery.
func (f *pgFanout) checkLoop(ctx context.Context) {
	t := time.NewTicker(f.checkEvery)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
		err := f.sampleQueue(cctx)
		if err == nil {
			err = f.checkSeqs(cctx)
		}
		cancel()
		if err != nil && !failing && ctx.Err() == nil {
			f.log.Warn("sync fanout: periodic check failed", slog.String("error", migrateErrorSummary(err)))
		}
		failing = err != nil
	}
}

// checkSeqs hands every local room a reference to its document's last seq;
// a room behind it catches up from doc_updates, one that is not ignores it.
func (f *pgFanout) checkSeqs(ctx context.Context) error {
	ids := f.sink.roomIDs()
	for len(ids) > 0 {
		batch := ids[:min(len(ids), fanoutCheckBatch)]
		ids = ids[len(batch):]
		rows, err := f.pool.Query(ctx, fanoutCheckSQL, batch)
		if err != nil {
			return err
		}
		var items []fanoutItem
		var doc string
		var seq int64
		_, err = pgx.ForEachRow(rows, []any{&doc, &seq}, func() error {
			items = append(items, fanoutItem{kind: fanRef, doc: doc, seq: seq})
			return nil
		})
		if err != nil {
			return err
		}
		f.sink.deliver(items)
	}
	return nil
}

// sampleQueue reads pg_notification_queue_usage() into the stats and warns
// when it crosses fanoutQueueWarn.
func (f *pgFanout) sampleQueue(ctx context.Context) error {
	var usage float64
	if err := f.pool.QueryRow(ctx, "SELECT pg_notification_queue_usage()").Scan(&usage); err != nil {
		return err
	}
	old := math.Float64frombits(f.stats.queueUsage.Swap(math.Float64bits(usage)))
	if usage > fanoutQueueWarn && old <= fanoutQueueWarn {
		f.log.Warn("sync fanout: the NOTIFY queue is filling; a listener on this PostgreSQL server (any database) is not consuming",
			slog.Float64("queue_usage", usage))
	}
	return nil
}

func (f *pgFanout) listenLoop(ctx context.Context) {
	backoff := fanoutRetryMin
	for ctx.Err() == nil {
		heard, err := f.listenOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		f.listenPID.Store(0)
		f.stats.reconnects.Add(1)
		f.log.Warn("sync fanout: listener connection lost, reconnecting", slog.String("error", migrateErrorSummary(err)))
		if heard {
			backoff = fanoutRetryMin
		}
		sleepCtx(ctx, backoff/2+rand.N(backoff/2+1)) //nolint:gosec // jitter, not a secret
		backoff = min(2*backoff, fanoutRetryMax)
	}
}

// listenOnce connects, listens and receives until the connection fails;
// heard tells whether LISTEN succeeded.
func (f *pgFanout) listenOnce(ctx context.Context) (heard bool, err error) {
	cfg, err := pgx.ParseConfig(f.listenURL)
	if err != nil {
		return false, err
	}
	cfg.RuntimeParams["application_name"] = "collab-sync-listen"
	cctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
	conn, err := pgx.ConnectConfig(cctx, cfg)
	cancel()
	if err != nil {
		return false, err
	}
	defer conn.Close(context.Background()) //nolint:errcheck // the connection is dropped anyway
	lctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
	_, err = conn.Exec(lctx, "LISTEN "+pgx.Identifier{f.channel}.Sanitize()) // nosemgrep: go-session-state-through-pool
	cancel()
	if err != nil {
		return false, err
	}
	f.listenPID.Store(conn.PgConn().PID())
	f.markStale() // anything sent while not listening was missed
	for {
		wctx, cancel := context.WithTimeout(ctx, f.idlePing)
		n, err := conn.WaitForNotification(wctx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return true, nil
		case err != nil && pgconn.Timeout(err) && !conn.IsClosed():
			pctx, cancel := context.WithTimeout(ctx, syncDBTimeout)
			err = conn.Ping(pctx)
			cancel()
			if err != nil {
				return true, err
			}
		case err != nil:
			return true, err
		default:
			f.receive(n.Payload)
		}
	}
}

// receive puts the body of a signed payload of another pod into the inbox
// (the dispatcher decodes it), or marks
// every room stale when the inbox is full; anything else is counted and
// ignored (#356): a notification is never authoritative, so one that is
// dropped is healed by seq like a lost one. Listener goroutine only.
func (f *pgFanout) receive(payload string) {
	body, own, ok := f.open(payload)
	if own {
		return
	}
	if f.onReceive != nil && !f.onReceive(payload) {
		return
	}
	if !ok {
		f.stats.rejected.Add(1)
		if now := time.Now(); now.Sub(f.rejectLogged) > time.Minute {
			f.rejectLogged = now
			f.log.Warn("sync fanout: ignored a notification that no pod of this deployment signed (another version, another JWT_SECRET, a clock more than a minute off, a replay or a forgery)",
				slog.Int("bytes", len(payload)))
		}
		return
	}
	select {
	case f.inbox <- body:
	default:
		f.stats.dropped.Add(uint64(strings.Count(body, "\n")))
		f.markStale()
	}
}

// decodeFanout parses the lines after the header; malformed lines (another
// version) are skipped.
func decodeFanout(body string) []fanoutItem {
	var items []fanoutItem
	for line := range strings.SplitSeq(body, "\n") {
		fields := strings.Split(line, " ")
		if len(fields) < 2 || len(fields[0]) != 1 {
			continue
		}
		if it, ok := decodeLine(fields); ok {
			items = append(items, it)
		}
	}
	return items
}

// decodeLine parses the fields of one line of at least two fields; ok is
// false for a malformed line or an unknown kind.
func decodeLine(fields []string) (it fanoutItem, ok bool) {
	// A copy of the id: a substring would keep the whole notification
	// alive while the items wait in the inbox (#361).
	it = fanoutItem{kind: fanoutKind(fields[0][0]), doc: strings.Clone(fields[1])}
	var err error
	switch {
	case it.kind == fanUpdate && len(fields) == 4:
		it.seq, err = strconv.ParseInt(fields[2], 10, 64)
		if err == nil {
			it.data, err = decodeData(fields[3])
		}
	case it.kind == fanRef && len(fields) == 3:
		it.seq, err = strconv.ParseInt(fields[2], 10, 64)
	case it.kind == fanAwareness && len(fields) == 3:
		it.data, err = decodeData(fields[2])
		if err == nil && (len(it.data) < 2 || it.data[0] != msgAwareness) {
			err = errors.New("not an awareness frame")
		}
	case it.kind == fanCloseDoc, it.kind == fanCloseUser, it.kind == fanLink, it.kind == fanRecheck:
		it.acc, err = decodeAccess(it.kind, fields[2:])
	default:
		return it, false
	}
	return it, err == nil
}

// decodeData decodes base64 into a slice of its own, whose capacity is the
// size of its allocation (append rounds it up to the allocator's size
// class), so cap(data) is the memory a queued item's data holds.
func decodeData(s string) ([]byte, error) {
	return base64.StdEncoding.AppendDecode(nil, []byte(s))
}

func (f *pgFanout) markStale() {
	f.stale.Store(true)
	select {
	case f.poke <- struct{}{}:
	default:
	}
}

func (f *pgFanout) dispatchLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case body := <-f.inbox:
			if items := decodeFanout(body); len(items) > 0 {
				f.stats.received.Add(uint64(len(items)))
				f.sink.deliver(items)
			}
		case <-f.poke:
		}
		if f.stale.Swap(false) {
			f.sink.catchUpAll()
		}
	}
}

// sleepCtx sleeps for d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// remoteQueue holds the items of other pods for one room until the room
// goroutine takes them (#354). The dispatcher appends without waiting, so a
// room that is busy on the database (a lock wait, a slow compaction) delays
// only its own document. A full queue is dropped and the room marked stale:
// it then reads what it missed from the database instead.
type remoteQueue struct {
	wake chan struct{} // capacity 1: items or stale are waiting

	mu    sync.Mutex
	items []queuedItem
	// bytes: the memory the queue holds, counted in
	// syncCounters.remoteQueued: each item's data (its capacity) and every
	// slot of items (its capacity), filled or not (#361).
	bytes  int
	stale  bool // catch up from the database before the items
	closed bool // the room has stopped; nothing is queued any more
}

// queuedItem is what a room needs of a fanoutItem: not the document id,
// which is the room's, and which as a substring of the notification would
// keep the whole notification alive while the item waits (#361).
type queuedItem struct {
	kind fanoutKind
	seq  int64
	data []byte
	acc  *accessEvent
}

// queuedItemSize is the size of one slot of remoteQueue.items.
var queuedItemSize = int(reflect.TypeFor[queuedItem]().Size())

func newRemoteQueue() *remoteQueue { return &remoteQueue{wake: make(chan struct{}, 1)} }

func (q *remoteQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// take empties the queue and subtracts its bytes from the pod's count.
// Call with q.mu held.
func (q *remoteQueue) take(c *syncCounters) []queuedItem {
	items := q.items
	c.remoteQueued.Add(-int64(q.bytes))
	q.items, q.bytes = nil, 0
	return items
}

// push queues it for rm, or, past fanoutRoomQueueMax items or the pod's
// fanoutQueuedMax bytes, drops the room's queue and marks it stale. Never
// waits for the room.
func (h *hub) push(rm *room, it fanoutItem) {
	q := rm.remoteQ
	q.mu.Lock()
	defer q.signal()
	defer q.mu.Unlock()
	if q.stale || q.closed {
		// Stale: the catch-up reads every row committed before the room
		// takes the queue, this one included. Closed: no client is left.
		return
	}
	items := q.items
	if len(items) < fanoutRoomQueueMax && len(items) == cap(items) {
		items = slices.Grow(items, 1) // the old array is garbage once replaced
	}
	cost := cap(it.data) + (cap(items)-cap(q.items))*queuedItemSize
	if it.acc != nil {
		cost += accessEventSize
	}
	if len(q.items) >= fanoutRoomQueueMax || h.stats.remoteQueued.Load()+int64(cost) > fanoutQueuedMax {
		q.take(h.stats)
		h.stats.remoteOverflows.Add(1)
		q.stale = true
		return
	}
	q.items = append(items, queuedItem{kind: it.kind, seq: it.seq, data: it.data, acc: it.acc})
	q.bytes += cost
	h.stats.remoteQueued.Add(int64(cost))
}

// markStale makes rm catch up from the database; its queued items are
// dropped, as the catch-up reads them. Never waits for the room.
func (h *hub) markStale(rm *room) {
	q := rm.remoteQ
	q.mu.Lock()
	q.take(h.stats)
	q.stale = true
	q.mu.Unlock()
	q.signal()
}

// applyRemote takes the room's queue: when it is stale, a role recheck
// (an access change may have been missed, #185) and a catch-up first; then
// the items in order. Room goroutine only.
func (rm *room) applyRemote() {
	q := rm.remoteQ
	q.mu.Lock()
	items, stale := q.take(rm.hub.stats), q.stale
	q.stale = false
	q.mu.Unlock()
	if stale && len(rm.conns) > 0 && !rm.gone {
		rm.recheckRoles()
	}
	if stale && len(rm.conns) > 0 && !rm.gone {
		rm.catchUpOrResync(0)
	}
	for _, it := range items {
		rm.remote(it)
	}
}

// closeRemote drops what is still queued when the room stops, so its bytes
// leave the pod's count (#361), and queues nothing more. Room goroutine
// only.
func (rm *room) closeRemote() {
	q := rm.remoteQ
	q.mu.Lock()
	q.take(rm.hub.stats)
	q.closed = true
	q.mu.Unlock()
}

// deliver queues each item for its document's room on this pod; items of a
// document with no room here are dropped. Never waits for a room.
func (h *hub) deliver(items []fanoutItem) {
	for _, it := range items {
		rm := h.acquire(it.doc, false)
		if rm == nil {
			continue
		}
		h.push(rm, it)
		h.release(rm)
	}
}

// catchUpAll makes every room read the rows it may have missed. Never
// waits for a room.
func (h *hub) catchUpAll() {
	for _, id := range h.roomIDs() {
		rm := h.acquire(id, false)
		if rm == nil {
			continue
		}
		h.markStale(rm)
		h.release(rm)
	}
}

// remote applies an item of another pod. Room goroutine only.
func (rm *room) remote(it queuedItem) {
	if len(rm.conns) == 0 || rm.gone {
		return // a join reads the current state itself
	}
	switch it.kind {
	case fanAwareness:
		rm.broadcast(nil, it.data)
	case fanUpdate:
		switch {
		case it.seq <= rm.seq:
		case it.seq == rm.seq+1:
			rm.seq = it.seq
			rm.hub.stats.remoteRows.Add(1)
			rm.broadcast(nil, seqFrame(msgUpdate, uint64(it.seq), it.data))
		default:
			rm.catchUpOrResync(0)
		}
	case fanRef:
		if it.seq > rm.seq {
			rm.catchUpOrResync(0)
		}
	case fanCloseDoc:
		rm.closeMatching(matchAll, it.acc.code, closeDocReason(it.acc.code))
	case fanCloseUser:
		rm.closeMatching(matchUserUnlessRole(it.acc.user, it.acc.keep, it.acc.memberRole), closeForbidden, it.acc.reason)
	case fanLink:
		rm.closeMatching(matchLinkChange(it.acc.link), closeForbidden, "access changed")
	case fanRecheck:
		rm.recheckRoles()
	}
}

// closeDocReason is the close reason of closeDoc for code.
func closeDocReason(code websocket.StatusCode) string {
	if code == closeNotFound {
		return "document deleted"
	}
	return "access changed"
}

// recheckRolesSQL reads, in one query, the effective and membership role on
// live document $1 of each user in $2; no row at all when the document is
// gone or trashed.
var recheckRolesSQL = `SELECT u.id, ` + roleSQL("u.id") + `, COALESCE(m.role, '')
	FROM documents d CROSS JOIN unnest($2::bigint[]) AS u(id)
	LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = u.id
	WHERE d.id = $1::uuid AND d.trashed_at IS NULL`

// recheckRoles re-reads the role of every open socket's user in one query
// and closes, with 4403, each socket whose effective role changed; the
// others take their current membership role, so a later link change judges
// them by it. A document that is gone closes every socket with 4404; a
// failed read resyncs the room (every client rejoins, and a join re-reads
// its role). Used when an access change may have been missed (#185). Room
// goroutine only.
func (rm *room) recheckRoles() {
	if len(rm.conns) == 0 || rm.gone {
		return
	}
	rm.hub.stats.roleChecks.Add(1)
	users := make([]int64, 0, len(rm.conns))
	seen := map[int64]bool{}
	for c := range rm.conns {
		if !seen[c.userID] {
			seen[c.userID] = true
			users = append(users, c.userID)
		}
	}
	type roles struct{ role, member string }
	got := map[int64]roles{}
	ctx, cancel := context.WithTimeout(rm.hub.ctx, syncDBTimeout)
	defer cancel()
	rows, err := rm.hub.db.Query(ctx, recheckRolesSQL, rm.id, users)
	if err == nil {
		var user int64
		var role *string
		var member string
		_, err = pgx.ForEachRow(rows, []any{&user, &role, &member}, func() error {
			r := roles{member: member}
			if role != nil {
				r.role = *role
			}
			got[user] = r
			return nil
		})
	}
	switch {
	case err != nil:
		rm.hub.log().Info("sync: role recheck failed, resyncing", slog.String("doc_id", rm.id), slog.String("reason", err.Error()))
		rm.resync()
		return
	case len(got) == 0:
		rm.gone = true
		rm.closeAll(closeNotFound, "document deleted")
		return
	}
	rm.closeMatching(func(c *syncConn) bool {
		r := got[c.userID]
		if r.role != c.role {
			return true
		}
		c.memberRole = r.member
		return false
	}, closeForbidden, "access changed")
}

// catchUpOrResync catches up (see catchUp) or, when that fails, resyncs.
// Room goroutine only.
func (rm *room) catchUpOrResync(before int64) bool {
	ctx, cancel := context.WithTimeout(rm.hub.ctx, syncDBTimeout)
	defer cancel()
	if err := rm.catchUp(ctx, before); err != nil {
		rm.hub.log().Info("sync: catch-up failed, resyncing", slog.String("doc_id", rm.id), slog.String("reason", err.Error()))
		rm.resync()
		return false
	}
	return true
}

// errCatchUp: the rows a room lacks cannot all be sent in order (compacted
// into a newer snapshot, too many, or the document is gone).
var errCatchUp = errors.New("rows missing")

// catchUpSQL reads the log rows of document $1 after seq $2 up to $3, at
// most 64 at once.
const catchUpSQL = `SELECT seq, data FROM doc_updates WHERE doc_id = $1::uuid AND seq > $2 AND seq <= $3 ORDER BY seq LIMIT 64`

// catchUp broadcasts, in order, the committed rows after rm.seq: those
// before seq before, or, with before 0, up to the document's last seq. Each
// row must follow the previous one; a gap (rows compacted meanwhile) fails
// and the caller resyncs. Room goroutine only.
func (rm *room) catchUp(ctx context.Context, before int64) error {
	rm.hub.stats.catchUps.Add(1)
	target := before - 1
	if before == 0 {
		err := rm.hub.db.QueryRow(ctx, "SELECT last_seq FROM documents WHERE id = $1::uuid AND trashed_at IS NULL", rm.id).Scan(&target)
		if err != nil {
			return fmt.Errorf("%w: %w", errCatchUp, err)
		}
	}
	if target-rm.seq > fanoutCatchUpMax {
		return fmt.Errorf("%w: %d rows behind", errCatchUp, target-rm.seq)
	}
	for rm.seq < target {
		rows, err := rm.hub.db.Query(ctx, catchUpSQL, rm.id, rm.seq, target)
		if err != nil {
			return err
		}
		var seq int64
		var data []byte
		n := 0
		_, err = pgx.ForEachRow(rows, []any{&seq, &data}, func() error {
			if seq != rm.seq+1 {
				return fmt.Errorf("%w: seq %d after %d", errCatchUp, seq, rm.seq)
			}
			rm.seq = seq
			n++
			rm.hub.stats.remoteRows.Add(1)
			rm.broadcast(nil, seqFrame(msgUpdate, uint64(seq), data))
			return nil
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: seq %d to %d", errCatchUp, rm.seq+1, target)
		}
	}
	return nil
}
