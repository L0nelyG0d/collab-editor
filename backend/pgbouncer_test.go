package main

import (
	"context"
	"testing"
)

// A statement that fails when it is parsed (here: a missing table) and is
// sent again on the same connection gets the same error again, and the
// connection survives. Through PgBouncer 1.26.1 with pgx's default statement
// cache, the second Parse of the named statement closed the connection with
// FATAL "prepared statement name is already in use" (08P01); the pooled
// DATABASE_URL sets default_query_exec_mode=cache_describe against it (#186).
// scripts/pgbouncer-test.sh runs this suite through PgBouncer with that URL.
func TestFailedParseRetriedOnTheSameConnection(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	conn, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for try := 1; try <= 3; try++ {
		var n int
		err := conn.QueryRow(ctx, "SELECT count(*) FROM pgbouncer_test_no_such_table").Scan(&n)
		if !hasSQLState(err, "42P01") {
			t.Fatalf("try %d: got %v, want 42P01 (undefined_table) on a live connection", try, err)
		}
	}
	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("connection lost after the failed statements: %v", err)
	}
}
