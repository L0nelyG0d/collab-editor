package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
)

func compactFrame(seq uint64, state string) []byte {
	return append(seqFrame(msgCompact, seq, nil), state...)
}

// expectCompactRequest reads the next frame and checks it asks for seq.
func (w *wsClient) expectCompactRequest(seq uint64) {
	w.t.Helper()
	f := w.read()
	if f[0] != msgCompactRequest || len(f) != 9 || binary.BigEndian.Uint64(f[1:9]) != seq {
		w.t.Fatalf("want COMPACT_REQUEST %d, got %x", seq, f)
	}
}

// write sends one update and waits for its ack; returns the seq.
func (w *wsClient) write(msgID uint32, data string) uint64 {
	w.t.Helper()
	w.send(updateFrame(msgID, data))
	return w.expectAck(msgID)
}

type storedDoc struct {
	snapshot    string
	snapshotSeq int64
	lastSeq     int64
	rows        string // "seq:data ..." of doc_updates
}

func loadStored(t *testing.T, docID string) storedDoc {
	t.Helper()
	ctx := context.Background()
	db := testDB(t)
	var d storedDoc
	var snap []byte
	if err := db.QueryRow(ctx, "SELECT snapshot, snapshot_seq, last_seq FROM documents WHERE id = $1::uuid", docID).
		Scan(&snap, &d.snapshotSeq, &d.lastSeq); err != nil {
		t.Fatal(err)
	}
	d.snapshot = string(snap)
	rows, err := db.Query(ctx, "SELECT seq, data FROM doc_updates WHERE doc_id = $1::uuid ORDER BY seq", docID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var data []byte
		if err := rows.Scan(&seq, &data); err != nil {
			t.Fatal(err)
		}
		d.rows += fmt.Sprintf("%d:%s ", seq, data)
	}
	return d
}

func TestCompactionFlow(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.hub.compactAfter = 3
	s := env.sharedDoc()
	owner, _, _ := env.join(s.owner, s.id)
	editor, _, _ := env.join(s.editor, s.id)
	viewer, _, _ := env.join(s.viewer, s.id)

	for i := uint32(1); i <= 3; i++ {
		owner.write(i, fmt.Sprint("u", i))
		editor.expectUpdate(uint64(i), fmt.Sprint("u", i))
		viewer.expectUpdate(uint64(i), fmt.Sprint("u", i))
	}
	// The 4th row makes more than 3 after the (empty) snapshot: the writer
	// of that update, and only it, is asked.
	editor.write(4, "u4")
	editor.expectCompactRequest(4)
	owner.expectUpdate(4, "u4")
	viewer.expectUpdate(4, "u4")

	// COMPACT from a connection that was not asked, or for another seq, is
	// ignored. Frames are ordered per connection only, so each COMPACT is
	// followed by an acked write on the same connection before checking.
	owner.send(compactFrame(4, "WRONG-CONN"))
	owner.write(5, "u5")
	editor.expectUpdate(5, "u5")
	editor.send(compactFrame(3, "WRONG-SEQ"))
	editor.send(compactFrame(4, "S4"))
	editor.write(6, "u6")
	owner.expectUpdate(6, "u6")
	viewer.expectUpdate(5, "u5")
	viewer.expectUpdate(6, "u6")

	got := loadStored(t, s.id)
	if got.snapshot != "S4" || got.snapshotSeq != 4 || got.lastSeq != 6 || got.rows != "5:u5 6:u6 " {
		t.Fatalf("after compaction: %+v", got)
	}
	// A second COMPACT for the same request is ignored too.
	editor.send(compactFrame(4, "AGAIN"))
	editor.write(7, "u7")
	if got := loadStored(t, s.id); got.snapshot != "S4" {
		t.Fatalf("repeated COMPACT replaced the snapshot: %+v", got)
	}

	_, states, last := env.join(s.viewer, s.id)
	if want := []seqMsg{{4, "S4"}, {5, "u5"}, {6, "u6"}, {7, "u7"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 7 {
		t.Fatalf("join after compaction: %v, %d; want %v, 7", states, last, want)
	}
}

func TestCompactionSurvivesRestart(t *testing.T) {
	t.Parallel()
	env1 := newTestEnv(t)
	env1.srv.hub.compactAfter = 2
	c, _ := env1.registered()
	id := c.createDoc("Compact restart")["id"].(string)
	w, _, _ := env1.join(c, id)
	w.write(1, "a")
	w.write(2, "b")
	w.write(3, "c")
	w.expectCompactRequest(3)
	w.send(compactFrame(3, "ABC"))
	w.write(4, "d")
	env1.srv.Shutdown()
	env1.ts.Close()

	env2 := newTestEnv(t)
	w2, res, err := env2.dial(c, id)
	if err != nil {
		t.Fatalf("dial: %v %v", err, res)
	}
	states, last := w2.readSync()
	if want := []seqMsg{{3, "ABC"}, {4, "d"}}; fmt.Sprint(states) != fmt.Sprint(want) || last != 4 {
		t.Fatalf("after restart: %v, %d; want %v, 4", states, last, want)
	}
	// Seqs continue after the compacted range.
	if seq := w2.write(9, "e"); seq != 5 {
		t.Fatalf("next seq %d, want 5", seq)
	}
}

func TestCompactionRequestMovesOn(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.hub.compactAfter = 2
	s := env.sharedDoc()
	owner, _, _ := env.join(s.owner, s.id)
	editor, _, _ := env.join(s.editor, s.id)

	owner.write(1, "1")
	editor.expectUpdate(1, "1")
	owner.write(2, "2")
	editor.expectUpdate(2, "2")
	owner.write(3, "3")
	owner.expectCompactRequest(3)
	editor.expectUpdate(3, "3")

	// While the request is outstanding nobody else is asked.
	editor.write(4, "4")
	owner.expectUpdate(4, "4")
	editor.write(5, "5")
	owner.expectUpdate(5, "5")
	// Unanswered for another 2 rows: the current writer is asked and the
	// old request is withdrawn.
	editor.write(6, "6")
	editor.expectCompactRequest(6)
	owner.expectUpdate(6, "6")
	owner.send(compactFrame(3, "STALE"))
	owner.write(7, "7")
	editor.expectUpdate(7, "7")
	if got := loadStored(t, s.id); got.snapshotSeq != 0 {
		t.Fatalf("withdrawn request was accepted: %+v", got)
	}

	// The asked writer goes away without answering: the next writer is asked.
	// (Removal is used because the DELETE returns only after the room has
	// taken the close, which makes the order deterministic; a plain
	// disconnect goes through the same rm.drop.)
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	if r := s.owner.do("DELETE", "/api/documents/"+s.id+"/members/"+eu, nil); r.Code != 204 {
		t.Fatalf("remove editor = %d", r.Code)
	}
	editor.expectClose(closeForbidden)
	owner.write(8, "8")
	owner.expectCompactRequest(8)
	owner.send(compactFrame(8, "S8"))
	owner.write(9, "9")
	if got := loadStored(t, s.id); got.snapshot != "S8" || got.snapshotSeq != 8 || got.rows != "9:9 " {
		t.Fatalf("after compaction: %+v", got)
	}
}

func TestCompactionDefaultThreshold(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	if env.srv.hub.compactAfter != 200 {
		t.Fatalf("compactAfter = %d, want 200 (plan.md)", env.srv.hub.compactAfter)
	}
	c, _ := env.registered()
	id := c.createDoc("Threshold")["id"].(string)
	w, _, _ := env.join(c, id)
	// 200 rows after the snapshot: no request (the next frame is the ack).
	for i := uint32(1); i <= 200; i++ {
		w.write(i, "x")
	}
	w.write(201, "x")
	w.expectCompactRequest(201)
}
