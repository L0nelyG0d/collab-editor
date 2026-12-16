package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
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
