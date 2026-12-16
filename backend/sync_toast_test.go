package main

import (
	"context"
	"sync"
	"testing"
)

// Large values read a piece at a time with substring (#257).

// compressibleSQL is a subquery of n bytes of text that compresses well,
// like the text of a document.
const compressibleSQL = `(SELECT substring(convert_to(string_agg(
	'paragraph ' || g || ': lorem ipsum dolor sit amet, consectetur adipiscing elit. ', ''), 'UTF8') FROM 1 FOR $2)
	FROM generate_series(1, $2 / 60 + 1) g)`

// #257: a snapshot or log row larger than a piece is stored uncompressed
// (out of line), so that substring reads only its piece instead of
// decompressing everything before it.
func TestSyncLargeValuesStoredUncompressed(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Compressible")["id"].(string)
	ctx := context.Background()
	if _, err := env.srv.DB.Exec(ctx, `UPDATE documents SET snapshot = `+compressibleSQL+`, snapshot_seq = 1, last_seq = 2
		WHERE id = $1::uuid`, id, 8<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.DB.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 2, `+compressibleSQL+`)`,
		id, 1<<20); err != nil {
		t.Fatal(err)
	}
	var snap, row *string
	if err := env.srv.DB.QueryRow(ctx, `SELECT pg_column_compression(d.snapshot), pg_column_compression(u.data)
		FROM documents d JOIN doc_updates u ON u.doc_id = d.id WHERE d.id = $1::uuid`, id).Scan(&snap, &row); err != nil {
		t.Fatal(err)
	}
	if snap != nil || row != nil {
		t.Fatalf("a large compressible snapshot is stored with compression %v, a large row with %v; want none, so a piece is read without decompressing the value before it (#257)",
			compressionName(snap), compressionName(row))
	}
}

func compressionName(s *string) string {
	if s == nil {
		return "none"
	}
	return *s
}

// BenchmarkJoinSnapshotPieces reads an 8 MiB compressible snapshot whole,
// a piece at a time as a join does (33 pieces), and in a drain wave of 32
// joins reading it in pieces at once (#257).
//
//	go test -run '^$' -bench JoinSnapshotPieces -benchtime 10x ./...
func BenchmarkJoinSnapshotPieces(b *testing.B) {
	db, _ := benchPool(b)
	_, ids := benchOwner(b, db, 1, 0)
	ctx := context.Background()
	const size = 8 << 20
	if _, err := db.Exec(ctx, `UPDATE documents SET snapshot = `+compressibleSQL+`, snapshot_seq = 1 WHERE id = $1::uuid`,
		ids[0], size); err != nil {
		b.Fatal(err)
	}
	var compression *string
	if err := db.QueryRow(ctx, `SELECT pg_column_compression(snapshot) FROM documents WHERE id = $1::uuid`, ids[0]).
		Scan(&compression); err != nil {
		b.Fatal(err)
	}
	b.Logf("snapshot compression: %s", compressionName(compression))
	pieces := func() {
		for off := int64(0); off < size; off += joinPiece {
			var piece []byte
			if err := db.QueryRow(ctx, snapshotPieceSQL, ids[0], 1, off+1, min(joinPiece, size-off)).Scan(&piece); err != nil {
				b.Error(err)
				return
			}
		}
	}
	b.Run("whole", func(b *testing.B) {
		for b.Loop() {
			var snap []byte
			if err := db.QueryRow(ctx, `SELECT snapshot FROM documents WHERE id = $1::uuid`, ids[0]).Scan(&snap); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("pieces", func(b *testing.B) {
		for b.Loop() {
			pieces()
		}
	})
	b.Run("wave_of_32", func(b *testing.B) {
		for b.Loop() {
			var wg sync.WaitGroup
			for range 32 {
				wg.Go(pieces)
			}
			wg.Wait()
		}
	})
}
