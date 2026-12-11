package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

// During a rolling deploy the old and the new server run on one database for
// a moment, each with its own room for the same document. These tests run two
// servers to check that no committed update is lost.

// A client that answers COMPACT_REQUEST with exactly what it was sent must
// never cause an update written through the other server to be deleted.
func TestOverlappingServersCompactionKeepsUpdates(t *testing.T) {
	t.Parallel()
	oldEnv, newEnv := newTestEnv(t), newTestEnv(t)
	oldEnv.srv.hub.compactAfter = 3
	s := oldEnv.sharedDoc()

	var w *wsClient
	var have []string // what the client on the old server holds
	rejoin := func() {
		var states []seqMsg
		w, states, _ = oldEnv.join(s.owner, s.id)
		have = nil
		for _, st := range states {
			have = append(have, st.data)
		}
	}
	rejoin()
	other, _, _ := newEnv.join(s.editor, s.id)
	other.write(1, "<new-server>")

	compacted := false
	for id := uint32(1); id <= 10 && !compacted; id++ {
		data := fmt.Sprintf("<old-server-%d>", id)
		w.send(updateFrame(id, data))
		f, err := w.tryRead()
		if err != nil { // told to resync
			rejoin()
			continue
		}
		if f[0] != msgAck {
			t.Fatalf("want ACK, got %x", f)
		}
		have = append(have, data)
		if seq := binary.BigEndian.Uint64(f[5:13]); seq > 3 {
			w.expectCompactRequest(seq)
			w.send(compactFrame(seq, strings.Join(have, "")))
			w.write(100, "<after>") // COMPACT has been handled once this is acked
			compacted = true
		}
	}
	if !compacted {
		t.Fatal("no compaction was requested")
	}
	d := loadStored(t, s.id)
	if d.snapshotSeq == 0 {
		t.Fatal("the snapshot was not stored")
	}
	for _, want := range []string{"<new-server>", "<old-server-1>", "<old-server-2>"} {
		if !strings.Contains(d.snapshot+d.rows, want) {
			t.Errorf("update %s was lost: snapshot %q, rows %q", want, d.snapshot, d.rows)
		}
	}
}

// Everyone in a room that missed a row is told to reconnect, whether the gap
// shows on an update or on a join, and then has every row.
func TestOverlappingServersResync(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// reveal makes the old server notice the gap.
		reveal func(env *testEnv, s sharedDoc, owner *wsClient)
		want   []seqMsg
	}{
		{"on update", func(_ *testEnv, _ sharedDoc, owner *wsClient) {
			owner.send(updateFrame(1, "old"))
			owner.expectClose(websocket.StatusGoingAway)
		}, []seqMsg{{1, "new"}, {2, "old"}}},
		{"on join", func(env *testEnv, s sharedDoc, owner *wsClient) {
			joined, states, last := env.join(s.editor, s.id)
			if fmt.Sprint(states) != "[{1 new}]" || last != 1 {
				env.t.Fatalf("joiner got %v, %d", states, last)
			}
			owner.expectClose(websocket.StatusGoingAway)
			joined.write(1, "old") // the joiner itself is current and stays
		}, []seqMsg{{1, "new"}, {2, "old"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			oldEnv, newEnv := newTestEnv(t), newTestEnv(t)
			s := oldEnv.sharedDoc()
			owner, _, _ := oldEnv.join(s.owner, s.id)
			viewer, _, _ := oldEnv.join(s.viewer, s.id)
			other, _, _ := newEnv.join(s.editor, s.id)
			other.write(1, "new")

			tt.reveal(oldEnv, s, owner)
			viewer.expectClose(websocket.StatusGoingAway)
			_, states, last := oldEnv.join(s.viewer, s.id)
			if fmt.Sprint(states) != fmt.Sprint(tt.want) || last != 2 {
				t.Fatalf("after resync got %v, %d; want %v, 2", states, last, tt.want)
			}
		})
	}
}

// tryRead is read without failing the test when the connection is closed.
func (w *wsClient) tryRead() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	_, data, err := w.conn.Read(ctx)
	return data, err
}
