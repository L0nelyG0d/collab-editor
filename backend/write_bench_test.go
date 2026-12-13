package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Benchmarks of the live write (#180): time per storeUpdate and database
// round trips per write, counted by a query tracer, for an owner with one
// document and for one at the limits (100 documents with 50 versions each).
//
//	go test -run '^$' -bench StoreUpdate -benchtime 2000x ./...

// queryCounter is a pgx tracer that counts the statements sent, BEGIN and
// COMMIT included; each is one round trip to the database.
type queryCounter struct{ n atomic.Int64 }

func (q *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	q.n.Add(1)
	return ctx
}

func (q *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// benchPool opens a pool on the test database whose statements are counted.
func benchPool(b *testing.B) (*pgxpool.Pool, *queryCounter) {
	b.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		b.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		b.Fatal(err)
	}
	counter := &queryCounter{}
	cfg.ConnConfig.Tracer = counter
	cfg.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(pool.Close)
	if err := applySchema(context.Background(), pool); err != nil {
		b.Fatal(err)
	}
	return pool, counter
}

// benchOwner creates a user who owns docs documents with versions versions
// of 200 bytes each, and returns the user and the documents.
func benchOwner(b *testing.B, db *pgxpool.Pool, docs, versions int) (int64, []string) {
	b.Helper()
	ctx := context.Background()
	raw := make([]byte, 8)
	rand.Read(raw) //nolint:errcheck // never fails
	var owner int64
	if err := db.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id",
		"b_"+hex.EncodeToString(raw)).Scan(&owner); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		db.Exec(ctx, "DELETE FROM documents WHERE owner_id = $1", owner) //nolint:errcheck // cleanup
		db.Exec(ctx, "DELETE FROM users WHERE id = $1", owner)           //nolint:errcheck // cleanup
	})
	rows, err := db.Query(ctx, `INSERT INTO documents (owner_id, title)
		SELECT $1, 'bench ' || g FROM generate_series(1, $2) g RETURNING id::text`, owner, docs)
	if err != nil {
		b.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO doc_versions (doc_id, name, state, author_id)
		SELECT d.id, 'v' || g, convert_to(repeat('v', 200), 'UTF8'), $1
		FROM documents d, generate_series(1, $2) g WHERE d.owner_id = $1`, owner, versions); err != nil {
		b.Fatal(err)
	}
	return owner, ids
}

func BenchmarkStoreUpdate(b *testing.B) {
	data := []byte(strings.Repeat("k", 24)) // about one keystroke of Yjs
	for _, tc := range []struct {
		name             string
		docs, versions   int
		parallelSameUser bool
	}{
		{name: "owner_with_1_document", docs: 1},
		{name: "owner_with_100_documents_and_5000_versions", docs: 100, versions: 50},
		{name: "8_writers_same_owner_100_documents_and_5000_versions", docs: 100, versions: 50, parallelSameUser: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			db, counter := benchPool(b)
			owner, ids := benchOwner(b, db, tc.docs, tc.versions)
			h := newHub(db)
			b.Cleanup(h.cancel)
			h.maxStorage = func() int64 { return 1 << 40 }
			store := func(id string) {
				rm := &room{id: id, hub: h}
				if _, _, err := benchStore(rm, owner, data); err != nil {
					b.Fatal(err)
				}
			}
			store(ids[0]) // prepares the statements
			counter.n.Store(0)
			b.ResetTimer()
			if tc.parallelSameUser {
				var next atomic.Int64
				b.SetParallelism(2) // 2 x GOMAXPROCS(4) = 8 writers
				b.RunParallel(func(pb *testing.PB) {
					id := ids[int(next.Add(1))%len(ids)]
					for pb.Next() {
						store(id)
					}
				})
			} else {
				for range b.N {
					store(ids[0])
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(counter.n.Load())/float64(b.N), "roundtrips/op")
		})
	}
}

// benchStore writes data to rm's document as user (the owner).
func benchStore(rm *room, user int64, data []byte) (int64, int64, error) {
	_ = user
	return rm.storeUpdate(context.Background(), data)
}
