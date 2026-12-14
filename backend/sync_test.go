package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const wsTimeout = 10 * time.Second

// wsClient is a test WebSocket client speaking the sync protocol.
type wsClient struct {
	t    *testing.T
	conn *websocket.Conn
}

// dial opens the sync socket of docID as client c; hdr adds headers.
func (e *testEnv) dial(c *client, docID string, hdr ...string) (*wsClient, *http.Response, error) {
	e.t.Helper()
	h := http.Header{}
	if ck := c.cookie(); ck != "" {
		h.Set("Cookie", sessionCookie+"="+ck)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		h.Set(hdr[i], hdr[i+1])
	}
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	url := "ws" + strings.TrimPrefix(e.ts.URL, "http") + "/api/documents/" + docID + "/ws"
	conn, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return nil, res, err
	}
	conn.SetReadLimit(-1)
	e.t.Cleanup(func() { conn.CloseNow() }) //nolint:errcheck // test cleanup
	return &wsClient{t: e.t, conn: conn}, res, nil
}

// join dials and reads the initial sync; it returns the STATE frames and the
// SYNC_DONE seq.
func (e *testEnv) join(c *client, docID string) (*wsClient, []seqMsg, uint64) {
	e.t.Helper()
	w, res, err := e.dial(c, docID)
	if err != nil {
		e.t.Fatalf("dial: %v (response %v)", err, res)
	}
	states, last := w.readSync()
	return w, states, last
}

type seqMsg struct {
	seq  uint64
	data string
}

func (w *wsClient) read() []byte {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	typ, data, err := w.conn.Read(ctx)
	if err != nil {
		w.t.Fatalf("read: %v", err)
	}
	if typ != websocket.MessageBinary || len(data) == 0 {
		w.t.Fatalf("read: got %v frame %q", typ, data)
	}
	return data
}

// readSync reads STATE frames up to SYNC_DONE.
func (w *wsClient) readSync() ([]seqMsg, uint64) {
	w.t.Helper()
	var states []seqMsg
	for {
		f := w.read()
		switch f[0] {
		case msgState:
			states = append(states, seqMsg{binary.BigEndian.Uint64(f[1:9]), string(f[9:])})
		case msgSyncDone:
			if len(f) != 9 {
				w.t.Fatalf("SYNC_DONE frame %x", f)
			}
			return states, binary.BigEndian.Uint64(f[1:9])
		default:
			w.t.Fatalf("during sync got frame type %d", f[0])
		}
	}
}

func (w *wsClient) send(frame []byte) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	if err := w.conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		w.t.Fatalf("write: %v", err)
	}
}

func updateFrame(msgID uint32, data string) []byte {
	b := make([]byte, 5+len(data))
	b[0] = msgUpdate
	binary.BigEndian.PutUint32(b[1:5], msgID)
	copy(b[5:], data)
	return b
}

// expectAck reads the next frame and checks it acks msgID; it returns the seq.
func (w *wsClient) expectAck(msgID uint32) uint64 {
	w.t.Helper()
	f := w.read()
	if f[0] != msgAck || len(f) != 13 || binary.BigEndian.Uint32(f[1:5]) != msgID {
		w.t.Fatalf("want ACK %d, got %x", msgID, f)
	}
	return binary.BigEndian.Uint64(f[5:13])
}

// expectUpdate reads the next frame and checks it is a broadcast UPDATE.
func (w *wsClient) expectUpdate(seq uint64, data string) {
	w.t.Helper()
	f := w.read()
	if f[0] != msgUpdate || len(f) < 9 || binary.BigEndian.Uint64(f[1:9]) != seq || string(f[9:]) != data {
		w.t.Fatalf("want UPDATE seq %d %q, got %x", seq, data, f)
	}
}

// expectClose reads until the connection closes and checks the close code.
func (w *wsClient) expectClose(code websocket.StatusCode) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	for {
		_, _, err := w.conn.Read(ctx)
		if err == nil {
			continue
		}
		if got := websocket.CloseStatus(err); got != code {
			w.t.Fatalf("closed with %d (%v), want %d", got, err, code)
		}
		return
	}
}

func storedUpdates(t *testing.T, docID string) (count int, lastSeq int64) {
	t.Helper()
	err := testDB(t).QueryRow(context.Background(),
		"SELECT (SELECT count(*) FROM doc_updates WHERE doc_id = $1::uuid), (SELECT last_seq FROM documents WHERE id = $1::uuid)",
		docID).Scan(&count, &lastSeq)
	if err != nil {
		t.Fatal(err)
	}
	return count, lastSeq
}

func TestSyncHandshakeErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	tests := []struct {
		name string
		c    *client
		id   string
		hdr  []string
		want int
	}{
		{"no session", env.client(), s.id, nil, 401},
		{"non-member", s.outsider, s.id, nil, 404},
		{"unknown document", s.owner, "22222222-2222-2222-2222-222222222222", nil, 404},
		{"not a uuid", s.owner, "nope", nil, 404},
		{"foreign origin", s.owner, s.id, []string{"Origin", "https://evil.example"}, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, res, err := env.dial(tt.c, tt.id, tt.hdr...)
			if err == nil || res == nil || res.StatusCode != tt.want {
				code := 0
				if res != nil {
					code = res.StatusCode
				}
				t.Fatalf("dial = %d (err %v), want %d", code, err, tt.want)
			}
		})
	}
	// Same origin is fine.
	w, _, err := env.dial(s.owner, s.id, "Origin", env.ts.URL)
	if err != nil {
		t.Fatalf("same-origin dial: %v", err)
	}
	if _, last := w.readSync(); last != 0 {
		t.Fatalf("new document SYNC_DONE %d, want 0", last)
	}
}

func TestSyncUpdateAckBroadcastAndJoin(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()

	owner, states, last := env.join(s.owner, s.id)
	if len(states) != 0 || last != 0 {
		t.Fatalf("empty document sync: %v, %d", states, last)
	}
	editor, _, _ := env.join(s.editor, s.id)
	viewer, _, _ := env.join(s.viewer, s.id)

	owner.send(updateFrame(7, "u1"))
	if seq := owner.expectAck(7); seq != 1 {
		t.Fatalf("ack seq %d, want 1", seq)
	}
	editor.expectUpdate(1, "u1")
	viewer.expectUpdate(1, "u1")

	editor.send(updateFrame(0xFFFFFFFF, "u2"))
	if seq := editor.expectAck(0xFFFFFFFF); seq != 2 {
		t.Fatalf("ack seq %d, want 2", seq)
	}
	owner.expectUpdate(2, "u2")
	viewer.expectUpdate(2, "u2")

	// A late joiner gets the log in order, then SYNC_DONE with the last seq.
	_, states, last = env.join(s.viewer, s.id)
	if want := []seqMsg{{1, "u1"}, {2, "u2"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 2 {
		t.Fatalf("late join got %v, %d; want %v, 2", states, last, want)
	}
	if n, seq := storedUpdates(t, s.id); n != 2 || seq != 2 {
		t.Fatalf("stored %d rows, last_seq %d; want 2, 2", n, seq)
	}
	// Each update moves the document to the top of the owner's list.
	doc := s.owner.do("GET", "/api/documents/"+s.id, nil).Body
	if doc["updatedAt"] == doc["createdAt"] {
		t.Fatalf("updatedAt did not change: %v", doc)
	}
}

// A stored log larger than the live-update queue cap must still open, however
// slowly the client starts reading.
func TestSyncSlowJoinerGetsALargeLog(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Big log")["id"].(string)
	const rows = 72 // 72 MiB, more than the live queue cap and the join byte limit
	_, err := env.srv.DB.Exec(context.Background(), `
		INSERT INTO doc_updates (doc_id, seq, data)
		SELECT $1::uuid, g, convert_to(repeat('x', 1048576), 'UTF8') FROM generate_series(1, $2::int) g`, id, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = env.srv.DB.Exec(context.Background(),
		`UPDATE documents SET last_seq = $2 WHERE id = $1::uuid`, id, rows); err != nil {
		t.Fatal(err)
	}
	w, res, err := env.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v (response %v)", err, res)
	}
	time.Sleep(2 * time.Second) // read nothing while the server loads the log
	states, last := w.readSync()
	if len(states) != rows || last != rows {
		t.Fatalf("got %d frames, last seq %d; want %d", len(states), last, rows)
	}
}

func TestSyncSendsSnapshotThenLog(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Snap")["id"].(string)
	_, err := env.srv.DB.Exec(context.Background(), `
		UPDATE documents SET snapshot = 'SNAP', snapshot_seq = 5, last_seq = 7 WHERE id = $1::uuid;`, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.srv.DB.Exec(context.Background(), `
		INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 4, 'old'), ($1::uuid, 6, 'six'), ($1::uuid, 7, 'seven')`, id)
	if err != nil {
		t.Fatal(err)
	}
	w, states, last := env.join(c, id)
	if want := []seqMsg{{5, "SNAP"}, {6, "six"}, {7, "seven"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 7 {
		t.Fatalf("sync got %v, %d; want %v, 7", states, last, want)
	}
	w.send(updateFrame(1, "eight"))
	if seq := w.expectAck(1); seq != 8 {
		t.Fatalf("ack seq %d, want 8", seq)
	}
}

func TestSyncAwarenessRelayedNotStored(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	owner, _, _ := env.join(s.owner, s.id)
	viewer, _, _ := env.join(s.viewer, s.id)

	aw := []byte{msgAwareness, 1, 2, 3}
	viewer.send(aw) // viewers share their cursor too
	if f := owner.read(); !bytes.Equal(f, aw) {
		t.Fatalf("owner got %x, want the awareness frame %x", f, aw)
	}
	// Not echoed: the sender's next frame is the ack of its update.
	owner.send(updateFrame(1, "x"))
	owner.expectAck(1)
	viewer.expectUpdate(1, "x")

	_, states, _ := env.join(s.editor, s.id)
	if len(states) != 1 {
		t.Fatalf("a late joiner got %v; awareness must not be stored", states)
	}
}

func TestSyncViewerCannotWrite(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tests := []struct {
		name  string
		frame []byte
	}{
		{"update", updateFrame(1, "evil")},
		{"compact", append(seqFrame(msgCompact, 0, nil), "state"...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := env.sharedDoc()
			owner, _, _ := env.join(s.owner, s.id)
			viewer, _, _ := env.join(s.viewer, s.id)
			viewer.send(tt.frame)
			viewer.expectClose(closeForbidden)
			if n, seq := storedUpdates(t, s.id); n != 0 || seq != 0 {
				t.Fatalf("stored %d rows, last_seq %d after a viewer write", n, seq)
			}
			// Nothing reached the others: the owner's next frame is its own ack.
			owner.send(updateFrame(9, "ok"))
			if seq := owner.expectAck(9); seq != 1 {
				t.Fatalf("ack seq %d, want 1", seq)
			}
		})
	}
}

func TestSyncProtocolViolations(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Proto")["id"].(string)
	tests := []struct {
		name  string
		typ   websocket.MessageType
		frame []byte
		want  websocket.StatusCode
	}{
		{"text frame", websocket.MessageText, []byte{msgUpdate, 0, 0, 0, 1, 'x'}, websocket.StatusProtocolError},
		{"empty frame", websocket.MessageBinary, []byte{}, websocket.StatusProtocolError},
		{"unknown type", websocket.MessageBinary, []byte{9, 1, 2}, websocket.StatusProtocolError},
		{"server-only STATE", websocket.MessageBinary, seqFrame(msgState, 1, []byte("x")), websocket.StatusProtocolError},
		{"server-only ACK", websocket.MessageBinary, ackFrame(1, 1), websocket.StatusProtocolError},
		{"short UPDATE", websocket.MessageBinary, []byte{msgUpdate, 0, 0, 1}, websocket.StatusProtocolError},
		{"UPDATE without data", websocket.MessageBinary, []byte{msgUpdate, 0, 0, 0, 1}, websocket.StatusProtocolError},
		{"empty AWARENESS", websocket.MessageBinary, []byte{msgAwareness}, websocket.StatusProtocolError},
		{"short COMPACT", websocket.MessageBinary, []byte{msgCompact, 0, 0, 0, 0, 0, 0, 0, 1}, websocket.StatusProtocolError},
		{"UPDATE over 1 MiB", websocket.MessageBinary, updateFrame(1, strings.Repeat("x", maxFrame)), websocket.StatusMessageTooBig},
		{"AWARENESS over 1 MiB", websocket.MessageBinary, append([]byte{msgAwareness}, make([]byte, maxFrame)...), websocket.StatusMessageTooBig},
		{"COMPACT over 8 MiB", websocket.MessageBinary, append(seqFrame(msgCompact, 1, nil), make([]byte, maxCompactFrame)...), websocket.StatusMessageTooBig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := env.join(c, id)
			ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
			defer cancel()
			// The server may close while an oversized frame is still being
			// written; the close code is what matters.
			_ = w.conn.Write(ctx, tt.typ, tt.frame)
			w.expectClose(tt.want)
		})
	}
	if n, _ := storedUpdates(t, id); n != 0 {
		t.Fatalf("%d rows stored from rejected frames", n)
	}
}

func TestSyncLimitsAtTheBoundary(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Big")["id"].(string)
	w, _, _ := env.join(c, id)
	// Exactly 1 MiB is allowed.
	big := strings.Repeat("y", maxFrame-5)
	w.send(updateFrame(1, big))
	w.expectAck(1)
	// An unrequested COMPACT up to 8 MiB from an editor is ignored, not fatal.
	w.send(append(seqFrame(msgCompact, 1, nil), make([]byte, maxCompactFrame-9)...))
	w.send(updateFrame(2, "after"))
	if seq := w.expectAck(2); seq != 2 {
		t.Fatalf("ack seq %d, want 2", seq)
	}
	if _, states, _ := env.join(c, id); len(states) != 2 || states[0].data != big {
		t.Fatalf("stored state wrong: %d frames", len(states))
	}
}

func TestSyncDeleteClosesWith4404(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	owner, _, _ := env.join(s.owner, s.id)
	editor, _, _ := env.join(s.editor, s.id)
	if r := s.owner.do("DELETE", "/api/documents/"+s.id, nil); r.Code != 204 {
		t.Fatalf("delete = %d", r.Code)
	}
	owner.expectClose(closeNotFound)
	editor.expectClose(closeNotFound)
	if _, res, err := env.dial(s.owner, s.id); err == nil || res.StatusCode != 404 {
		t.Fatalf("dial after delete: err %v, want 404", err)
	}
}

func TestSyncUpdatesSurviveRestart(t *testing.T) {
	t.Parallel()
	env1 := newTestEnv(t)
	c, _ := env1.registered()
	id := c.createDoc("Durable")["id"].(string)
	w, _, _ := env1.join(c, id)
	w.send(updateFrame(1, "first"))
	w.expectAck(1)
	w.send(updateFrame(2, "second"))
	w.expectAck(2)

	// Stop the first server completely, then start a second one on the same
	// database.
	env1.srv.Shutdown()
	w.expectClose(websocket.StatusGoingAway)
	env1.ts.Close()

	env2 := newTestEnv(t)
	w2, res, err := env2.dial(c, id) // same session cookie, new server
	if err != nil {
		t.Fatalf("dial second server: %v %v", err, res)
	}
	states, last := w2.readSync()
	if want := []seqMsg{{1, "first"}, {2, "second"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 2 {
		t.Fatalf("after restart got %v, %d; want %v, 2", states, last, want)
	}
}

func TestSyncConcurrentWritersSeeOneOrder(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	const perClient = 20
	writers := []*client{s.owner, s.editor}
	conns := make([]*wsClient, len(writers))
	for i, c := range writers {
		conns[i], _, _ = env.join(c, s.id)
	}
	reader, _, _ := env.join(s.viewer, s.id)
	total := perClient * len(writers)

	// Each writer sends its updates while reading; every client must see
	// seqs 1..total exactly once and in order (ACKs for its own updates,
	// UPDATEs for the others').
	var wg sync.WaitGroup
	errs := make(chan error, len(writers)+1)
	check := func(w *wsClient, name string) {
		defer wg.Done()
		if err := readSeqsInOrder(w, uint64(total)); err != nil {
			errs <- fmt.Errorf("%s: %w", name, err)
		}
	}
	for i, w := range conns {
		wg.Add(1)
		go check(w, fmt.Sprintf("writer %d", i))
		go func() {
			for j := range perClient {
				ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
				err := w.conn.Write(ctx, websocket.MessageBinary, updateFrame(uint32(j), fmt.Sprintf("w%d-%d", i, j)))
				cancel()
				if err != nil {
					errs <- fmt.Errorf("writer %d: write: %v", i, err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go check(reader, "viewer")
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n, seq := storedUpdates(t, s.id); n != total || seq != int64(total) {
		t.Fatalf("stored %d rows, last_seq %d; want %d", n, seq, total)
	}
	_, states, last := env.join(s.viewer, s.id)
	if len(states) != total || last != uint64(total) {
		t.Fatalf("joiner got %d states, last %d; want %d", len(states), last, total)
	}
	for i, st := range states {
		if st.seq != uint64(i+1) {
			t.Fatalf("state %d has seq %d", i, st.seq)
		}
	}
}

func TestSyncRoomStopsWhenEmpty(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	closed := make(chan string, 1)
	env.srv.hub.onRoomClosed = func(id string) { closed <- id }
	c, _ := env.registered()
	id := c.createDoc("Room")["id"].(string)
	w, _, _ := env.join(c, id)
	if err := w.conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-closed:
		if got != id {
			t.Fatalf("closed room %s, want %s", got, id)
		}
	case <-time.After(wsTimeout):
		t.Fatal("room did not stop after its last client left")
	}
	env.srv.hub.mu.Lock()
	n := len(env.srv.hub.rooms)
	env.srv.hub.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d rooms left", n)
	}
}

// readSeqsInOrder reads frames until it has seen seqs 1..total, each once and
// in order: ACKs for the client's own updates, UPDATEs for the others'.
func readSeqsInOrder(w *wsClient, total uint64) error {
	for next := uint64(1); next <= total; next++ {
		ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
		_, f, err := w.conn.Read(ctx)
		cancel()
		if err != nil {
			return fmt.Errorf("read: %v", err)
		}
		var seq uint64
		switch f[0] {
		case msgAck:
			seq = binary.BigEndian.Uint64(f[5:13])
		case msgUpdate:
			seq = binary.BigEndian.Uint64(f[1:9])
		default:
			return fmt.Errorf("unexpected frame type %d", f[0])
		}
		if seq != next {
			return fmt.Errorf("got seq %d, want %d", seq, next)
		}
	}
	return nil
}

// TestSyncPanicLeavesRoomAndClosesSocket (#149): a panic inside a session
// still leaves the room, drops the hub reference and closes the client's
// socket, while the other members keep their connection.
func TestSyncPanicLeavesRoomAndClosesSocket(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	boom := []byte{msgAwareness, 0xEE, 0xEE}
	env.srv.hub.onFrame = func(data []byte) {
		if bytes.Equal(data, boom) {
			panic("synthetic session panic")
		}
	}
	closed := make(chan string, 1)
	env.srv.hub.onRoomClosed = func(id string) { closed <- id }
	s := env.sharedDoc()
	owner, _, _ := env.join(s.owner, s.id)
	viewer, _, _ := env.join(s.viewer, s.id)

	viewer.send(boom)
	viewer.expectClose(websocket.StatusInternalError)

	refs := func() int {
		env.srv.hub.mu.Lock()
		defer env.srv.hub.mu.Unlock()
		if rm := env.srv.hub.rooms[s.id]; rm != nil {
			return rm.refs
		}
		return 0
	}
	deadline := time.Now().Add(wsTimeout)
	for refs() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("room has %d references after the panic, want 1", refs())
		}
		time.Sleep(10 * time.Millisecond)
	}
	env.srv.hub.mu.Lock()
	rm := env.srv.hub.rooms[s.id]
	env.srv.hub.mu.Unlock()
	members := make(chan int, 1)
	rm.post(func() { members <- len(rm.conns) })
	if n := <-members; n != 1 {
		t.Fatalf("room has %d members after the panic, want only the owner", n)
	}

	// The owner's session is unaffected.
	owner.send(updateFrame(1, "x"))
	owner.expectAck(1)

	if err := owner.conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-closed:
		if got != s.id {
			t.Fatalf("closed room %s, want %s", got, s.id)
		}
	case <-time.After(wsTimeout):
		t.Fatal("room did not stop after its last client left")
	}
}
