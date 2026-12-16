package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Cross-pod fan-out (#184): two Servers ("pods") on the one test database,
// each with its own hub and LISTEN connection, on a channel of their own so
// that parallel tests do not hear each other.

// fanoutOpts adjusts a test pod's fan-out before it starts.
type fanoutOpts struct {
	pool       *pgxpool.Pool             // default testDB
	onReceive  func(payload string) bool // see pgFanout.onReceive
	tune       func(h *hub)              // e.g. compactAfter
	idlePing   time.Duration             // see pgFanout.idlePing
	flush      time.Duration             // default 5ms
	checkEvery time.Duration             // see pgFanout.checkEvery
	// asMain runs the fan-out on the hub's context, as main.go does, so
	// that Shutdown stops it.
	asMain bool
}

// testListenURL is the direct URL for LISTEN: TEST_DATABASE_LISTEN_URL when
// the suite runs through PgBouncer in transaction mode
// (scripts/pgbouncer-test.sh), where LISTEN on TEST_DATABASE_URL would hear
// nothing, else TEST_DATABASE_URL. The publisher uses the pooled URL, as in
// production.
func testListenURL() string {
	if u := os.Getenv("TEST_DATABASE_LISTEN_URL"); u != "" {
		return u
	}
	return os.Getenv("TEST_DATABASE_URL")
}

// fanoutPod starts a Server with fan-out on channel.
func fanoutPod(t *testing.T, channel string, o fanoutOpts) (*testEnv, *pgFanout) {
	t.Helper()
	pool := o.pool
	if pool == nil {
		pool = testDB(t)
	} else {
		testDB(t) // the schema
	}
	clock := newFakeClock()
	srv := NewServer(pool, testSecret, false)
	srv.Now = clock.Now
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.Shutdown)
	env := &testEnv{t: t, srv: srv, ts: ts, clock: clock}
	if o.tune != nil {
		o.tune(srv.hub)
	}
	flush := 5 * time.Millisecond
	if o.flush > 0 {
		flush = o.flush
	}
	f := newPGFanout(pool, testListenURL(), flush, srv.hub, testSecret)
	f.channel = channel
	f.onReceive = o.onReceive
	if o.idlePing > 0 {
		f.idlePing = o.idlePing
	}
	if o.checkEvery > 0 {
		f.checkEvery = o.checkEvery
	}
	if o.asMain {
		done := startFanout(srv.hub, f)
		t.Cleanup(func() {
			srv.Shutdown()
			<-done
		})
	} else {
		srv.hub.fan = f
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	waitForFanout(t, "listener connected", func() bool { return f.listenPID.Load() != 0 })
	return env, f
}

// fanoutPair starts two pods on a new channel.
func fanoutPair(t *testing.T, a, b fanoutOpts) (*testEnv, *testEnv, *pgFanout, *pgFanout) {
	t.Helper()
	channel := "collab_sync_" + strings.TrimPrefix(uniqueName(t), "t_")
	ea, fa := fanoutPod(t, channel, a)
	eb, fb := fanoutPod(t, channel, b)
	return ea, eb, fa, fb
}

func waitForFanout(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wsTimeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// peer is a sync client that checks that it sees every row exactly once
// and in seq order; any close (a 1001 resync included) fails the test.
type peer struct {
	w         *wsClient
	rows      []string // rows[i] is seq i+1
	pending   map[uint32]string
	acks      map[uint32]uint64
	awareness [][]byte
	onCompact func(seq uint64)
	// forbid: an UPDATE with these bytes fails the test.
	forbid string
}

func joinPeer(env *testEnv, c *client, docID string) *peer {
	env.t.Helper()
	w, states, last := env.join(c, docID)
	if len(states) != 0 || last != 0 {
		env.t.Fatalf("a peer starts on an empty document, got %v, %d", states, last)
	}
	return &peer{w: w, pending: map[uint32]string{}, acks: map[uint32]uint64{}}
}

func (p *peer) next() {
	p.w.t.Helper()
	f := p.w.read()
	switch f[0] {
	case msgUpdate:
		if p.forbid != "" && string(f[9:]) == p.forbid {
			p.w.t.Fatalf("a client received the update %q, which is not in doc_updates", p.forbid)
		}
		if seq := binary.BigEndian.Uint64(f[1:9]); seq != uint64(len(p.rows))+1 {
			p.w.t.Fatalf("UPDATE seq %d after %d", seq, len(p.rows))
		}
		p.rows = append(p.rows, string(f[9:]))
	case msgAck:
		id, seq := binary.BigEndian.Uint32(f[1:5]), binary.BigEndian.Uint64(f[5:13])
		if seq != uint64(len(p.rows))+1 {
			p.w.t.Fatalf("ACK %d with seq %d after %d", id, seq, len(p.rows))
		}
		p.rows = append(p.rows, p.pending[id])
		p.acks[id] = seq
	case msgAwareness:
		p.awareness = append(p.awareness, f)
	case msgCompactRequest:
		if p.onCompact != nil {
			p.onCompact(binary.BigEndian.Uint64(f[1:9]))
		}
	default:
		p.w.t.Fatalf("unexpected frame %x", f)
	}
}

func (p *peer) send(id uint32, data string) {
	p.pending[id] = data
	p.w.send(updateFrame(id, data))
}

// write sends an update and reads until it is acked.
func (p *peer) write(id uint32, data string) uint64 {
	p.w.t.Helper()
	p.send(id, data)
	for {
		if seq, ok := p.acks[id]; ok {
			return seq
		}
		p.next()
	}
}

// upTo reads until the peer holds every row up to seq.
func (p *peer) upTo(seq int) {
	p.w.t.Helper()
	for len(p.rows) < seq {
		p.next()
	}
}

// storedRows returns the log of docID in seq order.
func storedRows(t *testing.T, docID string) []string {
	t.Helper()
	rows, err := testDB(t).Query(context.Background(), "SELECT data FROM doc_updates WHERE doc_id = $1::uuid ORDER BY seq", docID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var b []byte
		err := r.Scan(&b)
		return string(b), err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// 1,000 updates written alternately through two servers reach both clients
// complete and in seq order, with no 1001 close.
func TestFanoutTwoServersConverge(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	const n = 1000
	for i := range n {
		id := uint32(i + 1)
		if i%2 == 0 {
			owner.write(id, fmt.Sprintf("<a%d>", i))
		} else {
			editor.write(id, fmt.Sprintf("<b%d>", i))
		}
	}
	owner.upTo(n)
	editor.upTo(n)
	stored := storedRows(t, s.id)
	if len(stored) != n || !slices.Equal(owner.rows, stored) || !slices.Equal(editor.rows, stored) {
		t.Fatalf("stored %d rows; owner and editor hold %d and %d, equal to stored: %v, %v",
			len(stored), len(owner.rows), len(editor.rows), slices.Equal(owner.rows, stored), slices.Equal(editor.rows, stored))
	}
}

// An update too large for a notification is sent as a reference and read
// from doc_updates by the other server.
func TestFanoutLargeUpdateByReference(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	big := strings.Repeat("x", 100<<10)
	owner.write(1, big)
	owner.write(2, "small")
	editor.upTo(2)
	if editor.rows[0] != big || editor.rows[1] != "small" {
		t.Fatalf("editor got rows of %d and %d bytes", len(editor.rows[0]), len(editor.rows[1]))
	}
}

// A lost notification is healed by seq: by the next notification's gap, or
// by the other server's own write.
func TestFanoutLostNotificationHealsBySeq(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"next notification", "local write"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			var dropped atomic.Int32
			a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{onReceive: func(string) bool {
				return !dropped.CompareAndSwap(0, 1) // drop the first one
			}})
			s := a.sharedDoc()
			owner := joinPeer(a, s.owner, s.id)
			editor := joinPeer(b, s.editor, s.id)
			owner.write(1, "one")
			waitForFanout(t, "the first notification dropped", func() bool { return dropped.Load() == 1 })
			if tc == "next notification" {
				owner.write(2, "two")
				editor.upTo(2)
			} else {
				if seq := editor.write(1, "two"); seq != 2 {
					t.Fatalf("editor's write got seq %d", seq)
				}
			}
			if fmt.Sprint(editor.rows) != "[one two]" {
				t.Fatalf("editor holds %v", editor.rows)
			}
		})
	}
}

// Terminating the LISTEN connection mid-stream: the listener reconnects,
// catches up, and both clients converge with nothing lost.
func TestFanoutListenerReconnectHeals(t *testing.T) {
	t.Parallel()
	a, b, _, fb := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	owner.write(1, "<1>")
	editor.upTo(1)
	old := fb.listenPID.Load()
	if _, err := testDB(t).Exec(context.Background(), "SELECT pg_terminate_backend($1)", old); err != nil {
		t.Fatal(err)
	}
	waitForFanout(t, "the listener to notice", func() bool { return fb.listenPID.Load() != old })
	const n = 40
	for i := 2; i <= n; i++ { // written while the listener is down or reconnecting
		owner.write(uint32(i), fmt.Sprintf("<%d>", i))
	}
	editor.upTo(n)
	waitForFanout(t, "the listener back", func() bool { return fb.listenPID.Load() != 0 })
	if fb.stats.reconnects.Load() == 0 {
		t.Fatal("no reconnect counted")
	}
	if stored := storedRows(t, s.id); !slices.Equal(owner.rows, stored) || !slices.Equal(editor.rows, stored) {
		t.Fatalf("stored %v\nowner %v\neditor %v", stored, owner.rows, editor.rows)
	}
}

// A listener that hears nothing for its idle interval pings its connection
// and keeps it: no reconnect, and notifications still arrive afterwards.
func TestFanoutIdleListenerStaysConnected(t *testing.T) {
	t.Parallel()
	a, b, _, fb := fanoutPair(t, fanoutOpts{}, fanoutOpts{idlePing: 20 * time.Millisecond})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	pid := fb.listenPID.Load()
	time.Sleep(200 * time.Millisecond) // several idle intervals
	owner.write(1, "after idle")
	editor.upTo(1)
	if fb.listenPID.Load() != pid || fb.stats.reconnects.Load() != 0 {
		t.Fatalf("listener reconnected while idle: pid %d -> %d, %d reconnects", pid, fb.listenPID.Load(), fb.stats.reconnects.Load())
	}
}

// Cursors (awareness) of a client on one server reach a client on the
// other.
func TestFanoutAwarenessAcrossServers(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	frame := []byte{msgAwareness, 'c', 'u', 'r', 's', 'o', 'r'}
	owner.w.send(frame)
	for len(editor.awareness) == 0 {
		editor.next()
	}
	if string(editor.awareness[0]) != string(frame) {
		t.Fatalf("editor got awareness %x", editor.awareness[0])
	}
}

// Compaction with clients on both servers (#31's two-server test with
// fan-out): a client is only asked to compact at a seq it holds every row
// of, and the stored snapshot plus log still hold every update in order.
func TestFanoutCompactionKeepsEveryRow(t *testing.T) {
	t.Parallel()
	low := func(h *hub) { h.compactAfter = 3 }
	a, b, _, _ := fanoutPair(t, fanoutOpts{tune: low}, fanoutOpts{tune: low})
	s := a.sharedDoc()
	peers := []*peer{joinPeer(a, s.owner, s.id), joinPeer(b, s.editor, s.id)}
	compactions := 0
	for _, p := range peers {
		p.onCompact = func(seq uint64) {
			if uint64(len(p.rows)) < seq {
				t.Fatalf("asked to compact at %d holding %d rows", seq, len(p.rows))
			}
			compactions++
			p.w.send(compactFrame(seq, strings.Join(p.rows[:seq], "")))
		}
	}
	const n = 40
	var all []string
	for i := range n {
		data := fmt.Sprintf("<%d>", i+1)
		all = append(all, data)
		peers[i%2].write(uint32(i+1), data)
		for _, p := range peers {
			p.upTo(i + 1)
		}
	}
	if compactions == 0 {
		t.Fatal("no compaction was requested")
	}
	d := loadStored(t, s.id)
	if d.snapshotSeq == 0 {
		t.Fatal("no snapshot was stored")
	}
	rest := storedRows(t, s.id)
	if got, want := d.snapshot+strings.Join(rest, ""), strings.Join(all, ""); got != want {
		t.Fatalf("snapshot at %d plus log = %q, want %q", d.snapshotSeq, got, want)
	}
}

// txTracer records, per connection, whether pg_notify ran in a transaction
// that also wrote something.
type txTracer struct {
	mu         sync.Mutex
	inTx       map[*pgx.Conn]bool
	other      map[*pgx.Conn]bool // a statement other than SET LOCAL or pg_notify in the open transaction
	notified   map[*pgx.Conn]bool
	notifies   int
	violations []string
}

func newTxTracer() *txTracer {
	return &txTracer{inTx: map[*pgx.Conn]bool{}, other: map[*pgx.Conn]bool{}, notified: map[*pgx.Conn]bool{}}
}

func (tr *txTracer) see(conn *pgx.Conn, sql string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	s := strings.ToUpper(strings.TrimSpace(sql))
	switch {
	case s == "BEGIN" || strings.HasPrefix(s, "BEGIN "):
		tr.inTx[conn], tr.other[conn], tr.notified[conn] = true, false, false
	case s == "COMMIT" || s == "ROLLBACK":
		tr.inTx[conn], tr.other[conn], tr.notified[conn] = false, false, false
	case strings.Contains(s, "PG_NOTIFY") || strings.HasPrefix(s, "NOTIFY"):
		tr.notifies++
		if !tr.inTx[conn] || tr.other[conn] {
			tr.violations = append(tr.violations, sql)
		}
		tr.notified[conn] = true
	case s == strings.ToUpper(fanoutSyncOffSQL):
	default:
		if tr.inTx[conn] {
			tr.other[conn] = true
			if tr.notified[conn] {
				tr.violations = append(tr.violations, "after pg_notify: "+sql)
			}
		}
	}
}

func (tr *txTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	tr.see(conn, d.SQL)
	return ctx
}
func (tr *txTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (tr *txTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}
func (tr *txTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, d pgx.TraceBatchQueryData) {
	tr.see(conn, d.SQL)
}
func (tr *txTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// The publisher never issues NOTIFY inside a write transaction: every
// pg_notify of a pod whose pool is traced runs in a transaction of its own
// that holds nothing but SET LOCAL synchronous_commit and pg_notify.
func TestFanoutNotifyNeverInsideWriteTransaction(t *testing.T) {
	t.Parallel()
	testDB(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	tr := newTxTracer()
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	low := func(h *hub) { h.compactAfter = 3 }
	a, b, _, _ := fanoutPair(t, fanoutOpts{pool: pool, tune: low}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	owner.onCompact = func(seq uint64) { owner.w.send(compactFrame(seq, strings.Join(owner.rows[:seq], ""))) }
	for i := range 10 {
		owner.write(uint32(i+1), fmt.Sprintf("<%d>", i))
	}
	owner.w.send([]byte{msgAwareness, 1})
	editor.upTo(10)
	for len(editor.awareness) == 0 {
		editor.next()
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.notifies == 0 || len(tr.violations) > 0 {
		t.Fatalf("%d notifies traced; violations: %q", tr.notifies, tr.violations)
	}
}

// Without fan-out (SYNC_FANOUT unset) a room that sees a foreign row still
// resyncs as before (#31); TestOverlappingServersResync covers it. With
// fan-out the same overlap catches up instead of closing with 1001.
func TestFanoutOverlapCatchesUpInsteadOfResync(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{onReceive: func(string) bool { return false }})
	s := a.sharedDoc()
	owner := joinPeer(b, s.owner, s.id)
	viewer := joinPeer(b, s.viewer, s.id)
	other := joinPeer(a, s.editor, s.id)
	other.write(1, "new")
	// b hears nothing: its owner's write finds the gap and catches up.
	if seq := owner.write(1, "old"); seq != 2 {
		t.Fatalf("owner's write got seq %d", seq)
	}
	viewer.upTo(2)
	if fmt.Sprint(owner.rows, viewer.rows) != "[new old] [new old]" {
		t.Fatalf("owner %v, viewer %v", owner.rows, viewer.rows)
	}
	// A joiner on b while b's room is behind: the others are caught up too.
	other.write(2, "newer")
	_, states, last := b.join(s.editor, s.id)
	if last != 3 || len(states) != 3 {
		t.Fatalf("joiner got %v, %d", states, last)
	}
	viewer.upTo(3)
	if viewer.rows[2] != "newer" {
		t.Fatalf("viewer %v", viewer.rows)
	}
}

func TestFanoutSettingsFromEnv(t *testing.T) {
	t.Parallel()
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	s, err := fanoutSettingsFromEnv(env(), "postgres://db")
	if err != nil || s.Enabled || s.Flush != defaultFanoutFlush || s.ListenURL != "postgres://db" {
		t.Fatalf("defaults: %+v, %v", s, err)
	}
	s, err = fanoutSettingsFromEnv(env("SYNC_FANOUT", "postgres", "SYNC_FANOUT_FLUSH", "20ms", "DATABASE_LISTEN_URL", "postgres://direct"), "postgres://pooled")
	if err != nil || !s.Enabled || s.Flush != 20*time.Millisecond || s.ListenURL != "postgres://direct" {
		t.Fatalf("set: %+v, %v", s, err)
	}
	for _, bad := range [][]string{{"SYNC_FANOUT", "redis"}, {"SYNC_FANOUT_FLUSH", "0s"}, {"SYNC_FANOUT_FLUSH", "2s"}, {"SYNC_FANOUT_FLUSH", "x"}} {
		if _, err := fanoutSettingsFromEnv(env(bad...), "u"); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// recordingSink collects what a fanout delivers.
type recordingSink struct {
	mu      sync.Mutex
	items   []fanoutItem
	catchUp int
}

func (r *recordingSink) deliver(items []fanoutItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, items...)
}

func (r *recordingSink) catchUpAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.catchUp++
}

func (r *recordingSink) roomIDs() []string { return nil }

// Payloads stay under PostgreSQL's limit, large updates become references,
// awareness is coalesced per client, and a pod ignores its own payloads.
func TestFanoutPayloads(t *testing.T) {
	t.Parallel()
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	sub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	doc := "00000000-0000-0000-0000-000000000001"
	for seq := int64(1); seq <= 100; seq++ {
		pub.publishUpdate(doc, seq, []byte(strings.Repeat("y", 1000)))
	}
	pub.publishUpdate(doc, 101, make([]byte, fanoutInlineMax+1))
	c1, c2 := &syncConn{}, &syncConn{}
	pub.publishAwareness(doc, c1, []byte{msgAwareness, 1})
	pub.publishAwareness(doc, c1, []byte{msgAwareness, 2})
	pub.publishAwareness(doc, c2, []byte{msgAwareness, 3})
	payloads, seqs, _ := pub.take()
	if len(payloads) < 2 || seqs[doc] != 101 {
		t.Fatalf("%d payloads, seqs %v", len(payloads), seqs)
	}
	var got []fanoutItem
	for _, p := range payloads {
		if len(p) > fanoutPayloadMax {
			t.Fatalf("payload of %d bytes", len(p))
		}
		if _, own, _ := pub.open(p); !own {
			t.Fatalf("pod does not see its own payload as its own: %q", p[:40])
		}
		body, _, ok := sub.open(p)
		if !ok {
			t.Fatalf("payload not accepted by another pod: %q", p[:40])
		}
		got = append(got, decodeFanout(body)...)
	}
	updates, refs, aware := countItems(t, got)
	if updates != 100 || refs != 1 || aware != 2 {
		t.Fatalf("%d updates, %d references, %d awareness", updates, refs, aware)
	}
	if p, _, _ := pub.take(); p != nil {
		t.Fatalf("take twice: %d payloads", len(p))
	}
}

// countItems checks the items of TestFanoutPayloads and counts them by kind.
func countItems(t *testing.T, got []fanoutItem) (updates, refs, aware int) {
	t.Helper()
	for _, it := range got {
		switch it.kind {
		case fanUpdate:
			updates++
			if it.seq != int64(updates) || len(it.data) != 1000 {
				t.Fatalf("update %d: seq %d, %d bytes", updates, it.seq, len(it.data))
			}
		case fanRef:
			refs++
			if it.seq != 101 {
				t.Fatalf("reference seq %d", it.seq)
			}
		case fanAwareness:
			aware++
			if it.data[1] == 1 {
				t.Fatal("an older awareness frame of the same client was sent")
			}
		}
	}
	return updates, refs, aware
}

// A pod ignores its own payloads; a full inbox marks every room stale.
func TestFanoutReceiveOverflow(t *testing.T) {
	t.Parallel()
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	sub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	pub.publishUpdate("00000000-0000-0000-0000-000000000001", 1, []byte("x"))
	payloads, _, _ := pub.take()
	pub.receive(payloads[0])
	if len(pub.inbox) != 0 {
		t.Fatal("own payload received")
	}
	for range fanoutInboxLen {
		sub.receive(payloads[0])
	}
	if sub.stale.Load() {
		t.Fatal("stale before the inbox is full")
	}
	sub.receive(payloads[0])
	if !sub.stale.Load() || sub.stats.dropped.Load() == 0 {
		t.Fatal("overflow did not mark the rooms stale")
	}
}

// Past fanoutPendingMax, updates are sent as one reference per document,
// and a failed flush is kept as references.
func TestFanoutPendingIsBounded(t *testing.T) {
	t.Parallel()
	f := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	data := make([]byte, fanoutInlineMax)
	var seq int64
	for f.lineBytes <= fanoutPendingMax {
		seq++
		f.publishUpdate("d", seq, data)
	}
	inline := len(f.lines)
	for range 1000 {
		seq++
		f.publishUpdate("d", seq, data)
	}
	if len(f.lines) != inline || f.refs["d"] != seq {
		t.Fatalf("%d lines (was %d), reference %d of %d", len(f.lines), inline, f.refs["d"], seq)
	}
	_, seqs, _ := f.take()
	f.requeue(seqs, nil)
	if len(f.lines) != 0 || f.refs["d"] != seq {
		t.Fatalf("after requeue: %d lines, reference %d", len(f.lines), f.refs["d"])
	}
}

// Publish latency, from publishUpdate on one pod to delivery on the other,
// with the default flush interval:
//
//	go test -run '^$' -bench FanoutPublishLatency -benchtime 1000x ./...
func BenchmarkFanoutPublishLatency(b *testing.B) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		b.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()
	got := make(chan int64, 1024)
	sink := &chanSink{got}
	channel := fmt.Sprintf("collab_sync_bench_%d", time.Now().UnixNano())
	pub := newPGFanout(pool, testListenURL(), defaultFanoutFlush, &recordingSink{}, testSecret)
	sub := newPGFanout(pool, testListenURL(), defaultFanoutFlush, sink, testSecret)
	pub.channel, sub.channel = channel, channel
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, f := range []*pgFanout{pub, sub} {
		wg.Add(1)
		go func() { defer wg.Done(); f.run(ctx) }()
	}
	defer func() { cancel(); wg.Wait() }()
	for sub.listenPID.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	lat := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := range b.N {
		start := time.Now()
		pub.publishUpdate("00000000-0000-0000-0000-000000000001", int64(i+1), []byte("a typing update of about 40 bytes......"))
		for seq := range got {
			if seq == int64(i+1) {
				break
			}
		}
		lat = append(lat, time.Since(start))
		// Spread the publishes over the flush interval.
		time.Sleep(time.Duration(i%7) * time.Millisecond)
	}
	b.StopTimer()
	slices.Sort(lat)
	b.ReportMetric(float64(lat[len(lat)/2].Microseconds())/1000, "p50-ms")
	b.ReportMetric(float64(lat[len(lat)*95/100].Microseconds())/1000, "p95-ms")
}

type chanSink struct{ ch chan int64 }

func (c *chanSink) deliver(items []fanoutItem) {
	for _, it := range items {
		c.ch <- it.seq
	}
}
func (c *chanSink) catchUpAll()       {}
func (c *chanSink) roomIDs() []string { return nil }

// A room that is busy on the database delays only its own document (#354):
// while pod B's room of X waits on a row lock and pod A sends B an item for
// X, A's writes to Y still reach B's client of Y within a few flush
// intervals, and X catches up once the lock is released.
func TestFanoutBlockedRoomDoesNotStallOthers(t *testing.T) {
	t.Parallel()
	a, b, _, fb := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
	x, y := a.sharedDoc(), a.sharedDoc()
	xa, xb := joinPeer(a, x.owner, x.id), joinPeer(b, x.editor, x.id)
	ya, yb := joinPeer(a, y.owner, y.id), joinPeer(b, y.editor, y.id)

	ctx := context.Background()
	tx, err := testDB(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var lockPID int32
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM documents WHERE id = $1::uuid FOR UPDATE", x.id).Scan(&lockPID); err != nil {
		t.Fatal(err)
	}
	const hold = 2 * time.Second
	released := make(chan struct{})
	time.AfterFunc(hold, func() {
		defer close(released)
		_ = tx.Rollback(ctx)
	})
	t.Cleanup(func() { <-released })

	// B's room of X waits on the lock with B's write ...
	xb.send(1, "x from b")
	waitForFanout(t, "B's write to X waiting on the lock", func() bool {
		var n int
		err := testDB(t).QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))", lockPID).Scan(&n)
		return err == nil && n > 0
	})
	// ... and A sends B an item for X.
	received := fb.stats.received.Load()
	xa.w.send([]byte{msgAwareness, 'x'})
	waitForFanout(t, "B to receive A's cursor in X", func() bool { return fb.stats.received.Load() > received })

	var worst time.Duration
	for i := range 20 {
		start := time.Now()
		ya.write(uint32(i+1), fmt.Sprintf("<y%d>", i))
		yb.upTo(i + 1)
		worst = max(worst, time.Since(start))
	}
	t.Logf("Y: slowest of 20 writes from A to B's client took %v while X was blocked", worst)
	if worst > 500*time.Millisecond {
		t.Fatalf("a write to Y took %v to reach pod B while X was blocked for %v", worst, hold)
	}

	<-released
	xb.upTo(1)
	xa.upTo(1)
	if fmt.Sprint(xa.rows, xb.rows) != "[x from b] [x from b]" {
		t.Fatalf("X: A holds %v, B holds %v", xa.rows, xb.rows)
	}
}

// A room's queue of items from other pods is bounded: past
// fanoutRoomQueueMax items, or the pod's fanoutQueuedMax bytes, it is
// dropped and the room marked stale (#354); taking it resets the counters.
func TestFanoutRoomQueueIsBounded(t *testing.T) {
	t.Parallel()
	h := newHub(nil)
	rm := &room{id: "d", hub: h, remoteQ: newRemoteQueue(), conns: map[*syncConn]struct{}{}}
	for i := range fanoutRoomQueueMax {
		h.push(rm, fanoutItem{kind: fanUpdate, doc: "d", seq: int64(i + 1), data: []byte("xy")})
	}
	if q := rm.remoteQ; len(q.items) != fanoutRoomQueueMax || q.stale || h.stats.remoteQueued.Load() != int64(heldBy(q)) {
		t.Fatalf("%d items, stale %v, %d bytes queued, %d held", len(q.items), q.stale, h.stats.remoteQueued.Load(), heldBy(q))
	}
	h.push(rm, fanoutItem{kind: fanUpdate, doc: "d", seq: fanoutRoomQueueMax + 1, data: []byte("xy")})
	if q := rm.remoteQ; len(q.items) != 0 || !q.stale || h.stats.remoteQueued.Load() != 0 || h.stats.remoteOverflows.Load() != 1 {
		t.Fatalf("after overflow: %d items, stale %v, %d bytes queued, %d overflows", len(q.items), q.stale, h.stats.remoteQueued.Load(), h.stats.remoteOverflows.Load())
	}
	rm.applyRemote() // no connections: nothing to catch up
	h.push(rm, fanoutItem{kind: fanAwareness, doc: "d", data: make([]byte, fanoutQueuedMax+1)})
	if q := rm.remoteQ; len(q.items) != 0 || !q.stale || h.stats.remoteOverflows.Load() != 2 {
		t.Fatalf("over the pod's bytes: %d items, stale %v", len(q.items), q.stale)
	}
	rm.applyRemote()
	if q := rm.remoteQ; q.stale || len(q.items) != 0 || h.stats.remoteQueued.Load() != 0 {
		t.Fatalf("after taking: %d items, stale %v, %d bytes", len(q.items), q.stale, h.stats.remoteQueued.Load())
	}
}

// Items queued for busy rooms keep only what they need, and the bytes
// counted for them are the memory they hold (#361): 1,000 rooms busy on the
// database, fed full notifications of other pods' cursors as the
// dispatcher feeds them, grow the live heap by at most fanoutQueuedMax plus
// a small overhead. Before, each item kept its whole notification alive,
// and the same setup grew the heap by about 100 MiB.
func TestFanoutQueuedMemoryIsBounded(t *testing.T) {
	const rooms, docs, payloads, lines = 1000, 3000, 12000, 28
	h := newHub(nil)
	ids := make([]string, docs) // one in three has a room on this pod
	for i := range ids {
		ids[i] = fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
	}
	block := make(chan struct{})
	open := make([]*room, rooms)
	for i := range open {
		open[i] = h.acquire(ids[i], true)
		open[i].post(func() { <-block })
	}
	defer func() {
		close(block)
		for _, rm := range open {
			h.release(rm)
		}
	}()
	frames := make([]string, 64) // about 250 bytes a line
	for i := range frames {
		f := make([]byte, 180)
		f[0] = msgAwareness
		for j := 1; j < len(f); j++ {
			f[j] = byte(i*31 + j*7)
		}
		frames[i] = base64.StdEncoding.EncodeToString(f)
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var b strings.Builder
	for p := range payloads {
		b.Reset()
		for l := range lines {
			n := p*lines + l
			fmt.Fprintf(&b, "%c %s %s\n", fanAwareness, ids[(n*7919)%docs], frames[n%len(frames)])
		}
		h.deliver(decodeFanout(b.String()))
	}
	runtime.GC()
	runtime.ReadMemStats(&ms)
	grew := int64(ms.HeapAlloc) - int64(base)
	counted := h.stats.remoteQueued.Load()
	t.Logf("live heap grew %.1f MiB with %.1f MiB counted as queued (cap %d MiB), %d overflows",
		float64(grew)/(1<<20), float64(counted)/(1<<20), fanoutQueuedMax>>20, h.stats.remoteOverflows.Load())
	if counted > fanoutQueuedMax {
		t.Errorf("%d bytes counted as queued, over the cap of %d", counted, fanoutQueuedMax)
	}
	if bound := int64(fanoutQueuedMax + 1<<20); grew > bound {
		t.Errorf("live heap grew %.1f MiB with %.1f MiB counted as queued; want at most %.1f MiB (the cap plus 1 MiB)",
			float64(grew)/(1<<20), float64(counted)/(1<<20), float64(bound)/(1<<20))
	}
}

// The inbox holds at most fanoutInboxLen payloads, nothing derived from
// them (#361): full of signed payloads of the densest kind (references,
// about 170 items each), it grows the live heap by about their size.
func TestFanoutInboxMemoryIsBounded(t *testing.T) {
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	sub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	payloads := make([]string, fanoutInboxLen)
	size := 0
	for p := range payloads {
		var b strings.Builder
		for n := 0; b.Len() < fanoutPayloadMax-fanoutHeaderMax-50; n++ {
			fmt.Fprintf(&b, "%c %08x-0000-4000-8000-%012x %d\n", fanRef, p, n, n+1)
		}
		payloads[p] = pub.seal(b.String())
		size += len(payloads[p])
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	for i, p := range payloads {
		sub.receive(p)
		payloads[i] = "" // the inbox holds the only reference, as with pgconn's
	}
	runtime.GC()
	runtime.ReadMemStats(&ms)
	// The payloads were already counted in base; what receive adds on top
	// of them should be next to nothing.
	grew := int64(ms.HeapAlloc) - int64(base)
	t.Logf("inbox of %d payloads (%.1f MiB) added %.2f MiB of live heap", len(sub.inbox), float64(size)/(1<<20), float64(grew)/(1<<20))
	if len(sub.inbox) != fanoutInboxLen || sub.stale.Load() {
		t.Fatalf("%d in the inbox, stale %v", len(sub.inbox), sub.stale.Load())
	}
	if grew > 1<<20 {
		t.Errorf("a full inbox added %.1f MiB to the payloads it holds; want at most 1 MiB", float64(grew)/(1<<20))
	}
}

// A room that closes while items are queued for it subtracts their bytes
// (#361): otherwise the leaked bytes reach fanoutQueuedMax over time and
// every later item overflows.
func TestFanoutClosedRoomReleasesQueue(t *testing.T) {
	t.Parallel()
	const rooms = 200
	h := newHub(nil)
	var closed sync.WaitGroup
	closed.Add(rooms)
	h.onRoomClosed = func(string) { closed.Done() }
	block := make(chan struct{})
	for i := range rooms {
		id := fmt.Sprintf("doc-%d", i)
		rm := h.acquire(id, true)
		rm.post(func() { <-block })
		h.deliver([]fanoutItem{{kind: fanAwareness, doc: id, data: make([]byte, 1000)}})
		h.release(rm) // the last client left while the room was busy
	}
	close(block)
	closed.Wait()
	if n := h.stats.remoteQueued.Load(); n != 0 {
		t.Fatalf("%d bytes still counted as queued after every room closed", n)
	}
}

// heldBy is the memory q's items hold: their data and every slot (#361).
func heldBy(q *remoteQueue) int {
	n := cap(q.items) * queuedItemSize
	for _, it := range q.items {
		n += cap(it.data)
	}
	return n
}

// Updates acked just before a graceful shutdown still reach the other pods
// (#355): pod A, wired as main.go does, is shut down right after the ACK,
// before its next flush.
func TestFanoutShutdownFlushesPending(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{flush: time.Second, asMain: true}, fanoutOpts{})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	viewer := joinPeer(b, s.viewer, s.id)
	owner.write(1, "last words")
	a.srv.Shutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, f, err := viewer.w.conn.Read(ctx)
	if err != nil {
		t.Fatalf("the row acked before pod A shut down never reached pod B: %v", err)
	}
	if f[0] != msgUpdate || binary.BigEndian.Uint64(f[1:9]) != 1 || string(f[9:]) != "last words" {
		t.Fatalf("pod B's viewer got %x", f)
	}
}

// A row whose notification is lost for good (the publishing pod crashed
// inside its flush interval) reaches the other pod's clients by the
// periodic check of documents.last_seq, with no further write or join
// (#355); the check also samples pg_notification_queue_usage().
func TestFanoutPeriodicCheckHealsLostNotification(t *testing.T) {
	t.Parallel()
	a, b, _, fb := fanoutPair(t, fanoutOpts{}, fanoutOpts{
		checkEvery: 50 * time.Millisecond,
		onReceive:  func(string) bool { return false }, // hears nothing
	})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	viewer := joinPeer(b, s.viewer, s.id)
	owner.write(1, "unannounced")
	viewer.upTo(1)
	if viewer.rows[0] != "unannounced" {
		t.Fatalf("viewer holds %v", viewer.rows)
	}
	if err := fb.sampleQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	attrs := fmt.Sprint(fanoutStatsAttrs(b.srv.hub, fb))
	if u := math.Float64frombits(fb.stats.queueUsage.Load()); u < 0 || u > 1 || !strings.Contains(attrs, "fanout_queue_usage=") {
		t.Fatalf("queue usage %v; sync_stats %s", u, attrs)
	}
}

// A notification on the channel that no pod sent (any session of the
// database may NOTIFY) neither reaches clients nor hides the real row, and
// later joins do not resync (#356).
func TestFanoutForgedNotificationIsIgnored(t *testing.T) {
	t.Parallel()
	var heardA, heardB atomic.Int32
	hear := func(n *atomic.Int32) func(string) bool {
		return func(p string) bool {
			if strings.Contains(p, "attacker") {
				n.Add(1)
			}
			return true
		}
	}
	a, b, fa, _ := fanoutPair(t, fanoutOpts{onReceive: hear(&heardA)}, fanoutOpts{onReceive: hear(&heardB)})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	editor := joinPeer(b, s.editor, s.id)
	owner.write(1, "real1")
	editor.upTo(1)
	owner.forbid, editor.forbid = "EVIL", "EVIL"

	evil := fmt.Sprintf("u %s 2 RVZJTA==", s.id) // base64 of EVIL
	now := time.Now().UnixMilli()
	forgeries := []string{
		"1 attacker\n" + evil,
		fmt.Sprintf("2 attacker %d %s\n", now, strings.Repeat("0", 64)) + evil,
		fmt.Sprintf("2 attacker %d\n", now) + evil,
		"9 attacker\n" + evil,
	}
	for _, p := range forgeries {
		if _, err := testDB(t).Exec(context.Background(), "SELECT pg_notify($1, $2)", fa.channel, p); err != nil {
			t.Fatal(err)
		}
	}
	waitForFanout(t, "both pods to hear the forgeries", func() bool {
		return heardA.Load() == int32(len(forgeries)) && heardB.Load() == int32(len(forgeries))
	})
	time.Sleep(100 * time.Millisecond) // for the rooms to apply what they heard

	if seq := owner.write(2, "real2"); seq != 2 {
		t.Fatalf("owner's write got seq %d", seq)
	}
	editor.upTo(2)
	// A join on B finds B's room at the database's seq: no resync.
	_, states, last := b.join(s.viewer, s.id)
	if last != 2 || len(states) != 2 {
		t.Fatalf("joiner got %v, %d", states, last)
	}
	owner.write(3, "real3")
	editor.upTo(3)
	stored := storedRows(t, s.id)
	if !slices.Equal(owner.rows, stored) || !slices.Equal(editor.rows, stored) {
		t.Fatalf("stored %v\nowner %v\neditor %v", stored, owner.rows, editor.rows)
	}
}

// Only a current payload signed with the shared key is accepted (#356): not
// one with another key, a changed body or header, an old or future send
// time, or another version; each rejection is counted.
func TestFanoutPayloadSignature(t *testing.T) {
	t.Parallel()
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	sub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	stranger := newPGFanout(nil, "", time.Millisecond, nil, []byte("another secret of at least 32 bytes"))
	doc := "00000000-0000-0000-0000-000000000001"
	pub.publishUpdate(doc, 1, []byte("x"))
	payloads, _, _ := pub.take()
	good := payloads[0]
	if body, own, ok := sub.open(good); !ok || own || !strings.HasPrefix(body, "u "+doc+" 1 ") {
		t.Fatalf("a signed payload was refused: %q, %v, %v", body, own, ok)
	}
	header, body, _ := strings.Cut(good, "\n")
	fields := strings.Split(header, " ")
	resign := func(at int64, body string) string {
		a := strconv.FormatInt(at, 10)
		return strings.Join([]string{fanoutVersion, fields[1], a, fanoutMAC(pub.key, fields[1], a, body)}, " ") + "\n" + body
	}
	now := time.Now().UnixMilli()
	bad := map[string]string{
		"another key":    func() string { stranger.publishUpdate(doc, 1, []byte("x")); p, _, _ := stranger.take(); return p[0] }(),
		"changed body":   header + "\n" + strings.Replace(body, " 1 ", " 2 ", 1),
		"changed origin": strings.Replace(good, fields[1], "attacker", 1),
		"too old":        resign(now-2*fanoutMaxAge.Milliseconds(), body),
		"in the future":  resign(now+2*fanoutMaxAge.Milliseconds(), body),
		"version 1":      "1 " + fields[1] + "\n" + body,
		"no signature":   strings.Join(fields[:3], " ") + "\n" + body,
		"empty":          "",
	}
	for name, p := range bad {
		if _, own, ok := sub.open(p); ok || own {
			t.Errorf("%s: accepted (own %v)", name, own)
		}
		sub.receive(p)
	}
	if len(sub.inbox) != 0 || sub.stats.rejected.Load() != uint64(len(bad)) {
		t.Fatalf("%d in the inbox, %d rejected of %d", len(sub.inbox), sub.stats.rejected.Load(), len(bad))
	}
	sub.receive(resign(now, body))
	if len(sub.inbox) != 1 {
		t.Fatal("a re-signed current payload was refused")
	}
}

// Client to client latency across pods with the default flush interval:
// an owner on pod A writes, a viewer on pod B receives (#176 threshold: p95
// 50 ms). Logged; the run fails only far above it, as CI machines vary.
//
//	go test -run FanoutClientLatency -v ./...
func TestFanoutClientLatency(t *testing.T) {
	t.Parallel()
	a, b, _, _ := fanoutPair(t, fanoutOpts{flush: defaultFanoutFlush}, fanoutOpts{flush: defaultFanoutFlush})
	s := a.sharedDoc()
	owner := joinPeer(a, s.owner, s.id)
	viewer := joinPeer(b, s.viewer, s.id)
	const n = 300
	lat := make([]time.Duration, 0, n)
	for i := range n {
		time.Sleep(time.Duration(i%7) * time.Millisecond) // spread over the flush interval
		start := time.Now()
		owner.send(uint32(i+1), fmt.Sprintf("<%d>", i))
		viewer.upTo(i + 1)
		lat = append(lat, time.Since(start))
		owner.upTo(i + 1)
	}
	slices.Sort(lat)
	p50, p95 := lat[n/2], lat[n*95/100]
	t.Logf("write on A to UPDATE on B: p50 %v, p95 %v, max %v", p50, p95, lat[n-1])
	if p95 > 500*time.Millisecond {
		t.Fatalf("p95 %v", p95)
	}
}

// With SYNC_FANOUT off, main.go starts no fan-out and has nothing to wait
// for at shutdown.
func TestStartFanoutFromConfigOff(t *testing.T) {
	t.Parallel()
	h := newHub(nil)
	wait := startFanoutFromConfig(fanoutSettings{}, nil, h, testSecret)
	if h.fan != nil {
		t.Fatal("fan-out started while off")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wait(ctx)
}
