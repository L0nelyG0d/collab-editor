package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// startRun starts the real server the way the container does (run, configured
// from the environment) and stops it with SIGTERM, as Kubernetes does, when
// the test ends. It returns the base URL. Tests that use it must not run in
// parallel: it sets environment variables and signals the test process.
func startRun(t *testing.T) (base string, stopped <-chan struct{}, runErr *error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	t.Setenv("JWT_SECRET", string(testSecret))
	t.Setenv("PORT", port)
	t.Setenv("APP_ENV", "development")
	t.Setenv("STATIC_DIR", "")
	t.Setenv("TRUSTED_PROXIES", "")

	// A SIGTERM that arrives after run has stopped listening for it must not
	// kill the test binary.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)
	done := make(chan struct{})
	var errRun error
	go func() {
		errRun = run()
		close(done)
	}()
	t.Cleanup(func() {
		defer signal.Stop(sig)
		select {
		case <-done:
			return
		default:
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Errorf("SIGTERM: %v", err)
			return
		}
		select {
		case <-done:
			if errRun != nil {
				t.Errorf("run: %v", errRun)
			}
		case <-time.After(15 * time.Second):
			t.Error("run did not stop after SIGTERM")
		}
	})
	return "http://127.0.0.1:" + port, done, &errRun
}

// A pod that starts against a database whose schema is already current takes
// no table locks (#178). Before the fix every start ran schema.sql, whose
// ALTER TABLE, DROP/CREATE TRIGGER and CREATE INDEX statements lock documents
// and doc_updates even when there is nothing to change: the start waited for
// every open write, and every later write queued behind the start.
//
// Not parallel: it starts run(), which reads the environment and stops on
// SIGTERM.
func TestStartTakesNoTableLocks(t *testing.T) {
	db := testDB(t) // the schema is current
	ctx := context.Background()

	// A live write: a document whose update log another connection is
	// appending to, in a transaction that is still open.
	var owner int64
	if err := db.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id",
		fmt.Sprintf("schema-gate-%d", time.Now().UnixNano())).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	var doc string
	if err := db.QueryRow(ctx, "INSERT INTO documents (owner_id, title) VALUES ($1, 'Busy') RETURNING id::text",
		owner).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck // releases the write however the test ends
	if _, err := writer.Exec(ctx, "INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, 'x')", doc); err != nil {
		t.Fatal(err)
	}
	var writerPID int
	if err := writer.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&writerPID); err != nil {
		t.Fatal(err)
	}

	base, stopped, runErr := startRun(t)

	// Row-level writes (RowExclusiveLock) and reads are what a serving pod
	// takes; anything stronger, or any lock request still waiting, comes from
	// schema statements.
	const ddlLocks = `
		SELECT l.relation::regclass::text, l.mode, l.granted
		FROM pg_locks l
		WHERE l.locktype = 'relation'
		  AND l.relation IN ('documents'::regclass, 'doc_updates'::regclass)
		  AND l.pid <> $1
		  AND (NOT l.granted OR l.mode NOT IN ('AccessShareLock', 'RowShareLock', 'RowExclusiveLock'))`
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-stopped:
			t.Fatalf("run stopped before it served: %v", *runErr)
		default:
		}
		var table, mode string
		var granted bool
		err := db.QueryRow(ctx, ddlLocks, writerPID).Scan(&table, &mode, &granted)
		if err == nil {
			t.Fatalf("server start takes %s on %s (granted %t) while a write to doc_updates is open", mode, table, granted)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		if healthcheck(base+"/healthz") == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("server start did not finish within 5 s while a write to doc_updates is open")
}

// emptyDatabase returns a URL for a new, empty PostgreSQL schema in the test
// database: a connection made with it sees none of the tables of the shared
// test schema, as on a new database. The schema is dropped when the test ends.
// The URL sets search_path at connect, which only a session of its own keeps:
// through PgBouncer in transaction mode the next transaction may run on
// another server connection (#229). So it is built from
// TEST_DATABASE_LISTEN_URL, the direct URL to the same database, when that is
// set (scripts/pgbouncer-test.sh), and from TEST_DATABASE_URL otherwise.
func emptyDatabase(t *testing.T) string {
	t.Helper()
	db := testDB(t)
	name := fmt.Sprintf("schema_gate_%d", time.Now().UnixNano())
	if _, err := db.Exec(context.Background(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", name, err)
		}
	})
	direct := os.Getenv("TEST_DATABASE_LISTEN_URL")
	if direct == "" {
		direct = os.Getenv("TEST_DATABASE_URL")
	}
	u, err := url.Parse(direct)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	return u.String()
}

func openPool(t *testing.T, databaseURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func recordedSchema(t *testing.T, pool *pgxpool.Pool) (hash string, appliedAt time.Time) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), "SELECT hash, applied_at FROM schema_version").Scan(&hash, &appliedAt); err != nil {
		t.Fatalf("schema_version: %v", err)
	}
	return hash, appliedAt
}

func checkTablesExist(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, table := range []string{"users", "documents", "doc_updates", "doc_members", "doc_versions", "access_requests", "schema_version"} {
		var ok bool
		if err := pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok); err != nil || !ok {
			t.Errorf("table %s missing (err %v)", table, err)
		}
	}
}

// A new database is still fully created at the first start, and the next
// start finds it current.
func TestEmptyDatabaseIsCreatedAtFirstStart(t *testing.T) {
	pool := openPool(t, emptyDatabase(t))
	ctx := context.Background()
	applied, err := ensureSchema(ctx, pool)
	if err != nil || !applied {
		t.Fatalf("first start: applied %t, %v; want the schema applied", applied, err)
	}
	checkTablesExist(t, pool)
	if hash, _ := recordedSchema(t, pool); hash != schemaHash(schemaSQL) {
		t.Fatalf("recorded hash %s, want %s", hash, schemaHash(schemaSQL))
	}
	// The log_bytes triggers work in the new database.
	var owner int64
	if err := pool.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ('u', 'x') RETURNING id").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	var doc string
	if err := pool.QueryRow(ctx, "INSERT INTO documents (owner_id, title) VALUES ($1, 'd') RETURNING id::text", owner).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, 'four')", doc); err != nil {
		t.Fatal(err)
	}
	var logBytes int64
	if err := pool.QueryRow(ctx, "SELECT log_bytes FROM documents WHERE id = $1::uuid", doc).Scan(&logBytes); err != nil || logBytes != 4 {
		t.Fatalf("log_bytes %d (%v), want 4", logBytes, err)
	}
	applied, err = ensureSchema(ctx, pool)
	if err != nil || applied {
		t.Fatalf("second start: applied %t, %v; want nothing to do", applied, err)
	}
}

// A changed schema.sql is applied once when two servers start together: both
// find the old hash, both wait for the advisory lock, and the second one finds
// the new hash under the lock. Not parallel: it holds the schema's advisory
// lock, which every database test's schema check also takes.
func TestChangedSchemaIsAppliedOnceByTwoServers(t *testing.T) {
	databaseURL := emptyDatabase(t)
	first, second := openPool(t, databaseURL), openPool(t, databaseURL)
	ctx := context.Background()
	if _, err := ensureSchema(ctx, first); err != nil {
		t.Fatal(err)
	}
	// The new file counts its own runs.
	changed := schemaSQL + "\nCREATE TABLE IF NOT EXISTS schema_runs (n int);\nINSERT INTO schema_runs VALUES (1);\n"

	// Hold the advisory lock until both servers wait for it.
	holder, err := first.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck // released below; a no-op then
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		applied bool
		err     error
	}
	results := make(chan result, 2)
	for _, pool := range []*pgxpool.Pool{first, second} {
		go func() {
			applied, err := ensureSchemaSQL(ctx, pool, changed)
			results <- result{applied, err}
		}()
	}
	waitForSchemaLockWaiters(t, second, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	applies := 0
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatalf("start: %v", r.err)
		}
		if r.applied {
			applies++
		}
	}
	var runs int
	if err := first.QueryRow(ctx, "SELECT count(*) FROM schema_runs").Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if applies != 1 || runs != 1 {
		t.Fatalf("changed schema applied %d times (%d runs recorded), want once", applies, runs)
	}
	if hash, _ := recordedSchema(t, first); hash != schemaHash(changed) {
		t.Fatalf("recorded hash %s, want the changed file's %s", hash, schemaHash(changed))
	}
}

// waitForSchemaLockWaiters waits until want sessions wait for the schema's
// advisory lock.
func waitForSchemaLockWaiters(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND classid = 0 AND objid = $1 AND NOT granted`, schemaLockID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d sessions wait for the schema lock, want %d", waiting, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// "server migrate" applies the schema and returns without error (exit 0); a
// second run changes nothing.
func TestMigrateAppliesTheSchemaOnce(t *testing.T) {
	databaseURL := emptyDatabase(t)
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return databaseURL
		}
		return ""
	}
	if err := migrate(getenv); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool := openPool(t, databaseURL)
	checkTablesExist(t, pool)
	hash, appliedAt := recordedSchema(t, pool)
	if hash != schemaHash(schemaSQL) {
		t.Fatalf("recorded hash %s, want %s", hash, schemaHash(schemaSQL))
	}
	if err := migrate(getenv); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if _, again := recordedSchema(t, pool); !again.Equal(appliedAt) {
		t.Fatalf("second migrate applied the schema again (applied_at %v, then %v)", appliedAt, again)
	}
	if err := migrate(func(string) string { return "" }); err == nil {
		t.Fatal("migrate without DATABASE_URL succeeded")
	}
}

// laterSchema builds a synthetic upgrade relative to the embedded schema.
func laterSchema(t *testing.T, offset int) (string, int) {
	t.Helper()
	current, err := schemaFileVersion(schemaSQL)
	if err != nil {
		t.Fatal(err)
	}
	version := current + offset
	return schemaVersionLine.ReplaceAllString(schemaSQL, fmt.Sprintf("-- schema-version: %d", version)), version
}

// In a mixed-version window (a rolling update, a scale-out during a rollout,
// a rollback) servers of two schema versions start in turn against one
// database (#204). Only a file newer than the recorded schema is applied: a
// start with an older file skips the DDL, so it neither takes the table locks
// again nor runs its CREATE OR REPLACE FUNCTION over newer bodies. Before the
// fix the gate compared hashes for equality, so every start of the other
// version applied its file and recorded its own hash.
func TestOlderSchemaIsNotReappliedInAMixedRollout(t *testing.T) {
	pool := openPool(t, emptyDatabase(t))
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Two later versions of schema.sql; each defines schema_gate_f() with its
	// own body.
	file := func(offset int) (string, int) {
		sql, version := laterSchema(t, offset)
		return sql + fmt.Sprintf("\nCREATE OR REPLACE FUNCTION schema_gate_f() RETURNS int LANGUAGE sql AS 'SELECT %d';\n", version), version
	}
	older, oldVersion := file(1)
	newer, newVersion := file(2)
	starts := []struct {
		name, sql   string
		version     int
		wantApplied bool
	}{
		{"old pod", older, oldVersion, true},
		{"new pod", newer, newVersion, true},
		{"old pod", older, oldVersion, false},
		{"new pod", newer, newVersion, false},
		{"old pod (rollback)", older, oldVersion, false},
	}
	for i, s := range starts {
		applied, err := ensureSchemaSQL(ctx, pool, s.sql)
		if err != nil {
			t.Fatalf("start %d (%s, schema version %d): %v", i+1, s.name, s.version, err)
		}
		if applied != s.wantApplied {
			t.Fatalf("start %d (%s, schema version %d): applied %t, want %t", i+1, s.name, s.version, applied, s.wantApplied)
		}
	}
	var body int
	if err := pool.QueryRow(ctx, "SELECT schema_gate_f()").Scan(&body); err != nil || body != newVersion {
		t.Fatalf("schema_gate_f() = %d (%v), want %d: an older file replaced the newer function body", body, err, newVersion)
	}
}

// A schema file must carry its version line; without it no server applies it.
func TestSchemaFileVersion(t *testing.T) {
	if v, err := schemaFileVersion(schemaSQL); err != nil || v < 1 {
		t.Fatalf("db/schema.sql: version %d, %v; want a \"-- schema-version: N\" line with N >= 1", v, err)
	}
	if _, err := schemaFileVersion("CREATE TABLE t (n int);"); err == nil {
		t.Fatal("a file without a version line was accepted")
	}
}

// A schema change must not hold the reads and writes of documents behind it
// (#205). Its ALTER TABLE requests ACCESS EXCLUSIVE and waits behind any open
// transaction that has touched documents; every later read queues behind
// that request. Before the fix the apply had no lock_timeout, so the queue
// lasted until the open transaction ended or the start gave up (30 s, 5 min
// for "server migrate"). With a short lock_timeout and retries, a read waits
// at most about one lock timeout, and the apply still succeeds once the open
// transaction ends.
func TestSchemaApplyDoesNotHoldReadersBehindABusyTable(t *testing.T) {
	pool := openPool(t, emptyDatabase(t))
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, _ := laterSchema(t, 1)
	changed +=
		"\nCREATE TABLE IF NOT EXISTS schema_runs (n int);\n"

	// A long transaction that has read documents, such as the join of a large
	// document, is still open.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck // released below; a no-op then
	if _, err := holder.Exec(ctx, "SELECT count(*) FROM documents"); err != nil {
		t.Fatal(err)
	}

	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type result struct {
		applied bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		applied, err := ensureSchemaSQL(applyCtx, pool, changed)
		done <- result{applied, err}
	}()
	waitForLockRequest(t, pool, "documents")

	// Reads of documents, as every request makes, keep being answered.
	const maxWait = 4 * time.Second
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		readCtx, stop := context.WithTimeout(ctx, maxWait)
		start := time.Now()
		var n int
		err := pool.QueryRow(readCtx, "SELECT count(*) FROM documents").Scan(&n)
		stop()
		if err != nil {
			t.Fatalf("a read of documents waited %.1f s behind the schema apply and failed: %v", time.Since(start).Seconds(), err)
		}
	}

	// The open transaction ends; the apply then goes through.
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || !r.applied {
			t.Fatalf("apply after the transaction ended: applied %t, %v; want applied", r.applied, r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the apply did not finish within 15 s after the open transaction ended")
	}
}

// waitForLockRequest waits until a session waits for a lock on table.
func waitForLockRequest(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE locktype = 'relation' AND relation = $1::regclass AND NOT granted)`, table).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no session waits for a lock on %s", table)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// When the tables stay busy for the whole start, the apply fails when its
// context ends, with nothing applied, and does not wait beyond it (#205).
func TestSchemaApplyGivesUpWhileTablesStayBusy(t *testing.T) {
	pool := openPool(t, emptyDatabase(t))
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, nextVersion := laterSchema(t, 1)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck // ends the open transaction
	if _, err := holder.Exec(ctx, "SELECT count(*) FROM documents"); err != nil {
		t.Fatal(err)
	}
	const budget = 3 * time.Second
	applyCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	applied, err := ensureSchemaSQL(applyCtx, pool, changed)
	if took := time.Since(start); took > budget+time.Second {
		t.Fatalf("the apply returned after %.1f s, want within its %s context", took.Seconds(), budget)
	}
	if err == nil || applied {
		t.Fatalf("apply with documents busy: applied %t, %v; want an error", applied, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := pool.QueryRow(ctx, "SELECT version FROM schema_version").Scan(&version); err != nil || version != nextVersion-1 {
		t.Fatalf("recorded version %d (%v), want %d after the failed apply", version, err, nextVersion-1)
	}
}

// The schema apply must not keep the reads and writes of documents queued for
// longer than schemaLockTimeout in total (#215). Before the fix it kept every
// lock it had taken while it waited for the next table, so with open
// transactions on several tables, each ending just under the lock timeout,
// the waits added up within one attempt.
func TestSchemaApplyBoundsTheTotalWaitOfDocuments(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=20") // holders, probes and the apply
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, _ := laterSchema(t, 1)

	// Open transactions on several tables, as under load; each ends 1.7 s
	// after a session starts waiting for its table.
	holders := []struct{ table, mode string }{
		{"documents", "ACCESS SHARE"},
		{"doc_members", "ROW EXCLUSIVE"},
		{"doc_versions", "ROW EXCLUSIVE"},
		{"doc_updates", "ACCESS SHARE"},
	}
	var released sync.WaitGroup
	defer released.Wait()
	for _, h := range holders {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "LOCK TABLE "+h.table+" IN "+h.mode+" MODE"); err != nil {
			tx.Rollback(ctx) //nolint:errcheck // failing anyway
			t.Fatal(err)
		}
		released.Add(1)
		go func(table string) {
			defer released.Done()
			for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				var waiting bool
				if pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
					WHERE locktype = 'relation' AND relation = $1::regclass AND NOT granted)`, table).Scan(&waiting) != nil || waiting {
					break
				}
			}
			time.Sleep(1700 * time.Millisecond)
			tx.Rollback(ctx) //nolint:errcheck // ends the open transaction
		}(h.table)
	}

	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		applied, err := ensureSchemaSQL(applyCtx, pool, changed)
		if err == nil && !applied {
			err = fmt.Errorf("not applied")
		}
		done <- err
	}()

	// A reader and a writer of documents, as every request makes, keep
	// probing until the apply ends.
	probe := func(sql string) <-chan time.Duration {
		out := make(chan time.Duration, 1)
		go func() {
			var worst time.Duration
			for applyCtx.Err() == nil {
				start := time.Now()
				pctx, stop := context.WithTimeout(ctx, 20*time.Second)
				_, err := pool.Exec(pctx, sql)
				stop()
				worst = max(worst, time.Since(start))
				if err != nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			out <- worst
		}()
		return out
	}
	reads := probe("SELECT count(*) FROM documents")
	writes := probe("UPDATE documents SET title = title")

	if err := <-done; err != nil {
		t.Fatalf("apply: %v", err)
	}
	cancel()
	limit := schemaLockTimeout + 500*time.Millisecond
	if w := <-reads; w > limit {
		t.Errorf("a read of documents waited %.1f s behind the schema apply, want at most %s", w.Seconds(), limit)
	}
	if w := <-writes; w > limit {
		t.Errorf("a write of documents waited %.1f s behind the schema apply, want at most %s", w.Seconds(), limit)
	}
}

// A deadlock between the schema apply and another transaction is retried
// like a busy table, so a start or "server migrate" does not fail at once
// (#215, #221). The table-lock phase cannot deadlock any more (its waits
// with tables held end before any deadlock check, #220, and its first wait
// holds none, #240), so the cycle is formed while the file runs: the file waits for a lock outside the app's tables (an advisory lock
// here) that the other transaction holds, and that transaction then reads
// documents, which the apply holds. The apply waited first, so PostgreSQL
// aborts it with 40P01 after deadlock_timeout; it must retry and apply.
func TestSchemaApplyRetriesAfterADeadlock(t *testing.T) {
	pool := openPool(t, emptyDatabase(t))
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const key = 7_243_221
	changed, _ := laterSchema(t, 1)
	changed +=
		fmt.Sprintf("\nSELECT pg_advisory_xact_lock(%d);\n", key)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // ended below
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", key); err != nil {
		t.Fatal(err)
	}
	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type result struct {
		applied bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		applied, err := ensureSchemaSQL(applyCtx, pool, changed)
		done <- result{applied, err}
	}()
	// The apply holds every table and waits for the advisory lock.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND objid = $1 AND NOT granted)`, key).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the apply does not wait for the advisory lock")
		}
	}
	// The transaction now reads documents: a deadlock, with the apply as the
	// victim. The read goes through once the apply's attempt is rolled back.
	start := time.Now()
	rctx, stop := context.WithTimeout(ctx, 10*time.Second)
	_, err = tx.Exec(rctx, "SELECT count(*) FROM documents")
	stop()
	if err != nil {
		t.Fatalf("the read of documents failed: %v; want the apply to be the deadlock victim", err)
	}
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Fatalf("the read of documents waited only %s: no deadlock was formed", waited)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || !r.applied {
		t.Fatalf("apply after a deadlock: applied %t, %v; want applied", r.applied, r.err)
	}
}

// A schema apply must never make a request the victim of a deadlock (#220).
// The create, copy and transfer requests lock their owner's users row
// (lockUsage) and then touch documents. Before the fix the apply held
// documents while it waited for user_usage (busy with a live write) and then
// for users, which the request held: the request had started waiting first,
// so PostgreSQL aborted it with 40P01 (a 500).
func TestSchemaApplyDoesNotMakeARequestTheDeadlockVictim(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=10") // live write, request, apply and probes
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner, writer, doc := ownerWriterAndDocument(t, pool)
	changed, _ := laterSchema(t, 1)

	// A live write of another owner is in flight: it holds user_usage.
	live, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Rollback(ctx) //nolint:errcheck // ended below
	if _, err := live.Exec(ctx, "UPDATE user_usage SET stored_bytes = stored_bytes WHERE user_id = $1", writer); err != nil {
		t.Fatal(err)
	}

	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type result struct {
		applied bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		applied, err := ensureSchemaSQL(applyCtx, pool, changed)
		done <- result{applied, err}
	}()
	waitForLockRequest(t, pool, "user_usage")

	// A copy request: the owner's account first, then the source document.
	request := make(chan error, 1)
	go func() {
		rctx, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()
		request <- pgx.BeginFunc(rctx, pool, func(tx pgx.Tx) error {
			if _, _, err := lockUsage(rctx, tx, owner); err != nil {
				return err
			}
			_, err := tx.Exec(rctx, "SELECT 1 FROM documents WHERE id = $1::uuid FOR SHARE", doc)
			return err
		})
	}()
	// Once the request waits too (or has finished), the live write ends.
	waitForTwoWaitersOn(t, pool, "user_usage", request)
	if err := live.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-request; err != nil {
		t.Fatalf("a copy request during a schema apply failed: %v; want it to succeed", err)
	}
	if r := <-done; r.err != nil || !r.applied {
		t.Fatalf("apply: applied %t, %v; want applied", r.applied, r.err)
	}
}

// ownerWriterAndDocument adds two users and a document of the first.
func ownerWriterAndDocument(t *testing.T, pool *pgxpool.Pool) (owner, writer int64, doc string) {
	t.Helper()
	ctx := context.Background()
	if err := pool.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ('owner', 'x') RETURNING id").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ('writer', 'x') RETURNING id").Scan(&writer); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO documents (owner_id, title) VALUES ($1, 'd') RETURNING id::text", owner).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	return owner, writer, doc
}

// waitForTwoWaitersOn waits up to 2 s until two sessions wait for a lock on
// table, or until finished has a result.
func waitForTwoWaitersOn(t *testing.T, pool *pgxpool.Pool, table string, finished chan error) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && len(finished) == 0; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks
			WHERE locktype = 'relation' AND relation = $1::regclass AND NOT granted`, table).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= 2 {
			return
		}
	}
}

// A schema apply must get through on a table that is never free, as long as
// each transaction on it is shorter than schemaLockTimeout (#240). Four
// overlapping 1.5 s reads of documents keep it busy all the time; an apply
// that waits for it at most about 0.5 s per try (#220) never got it, and a
// start gave up after 30 s.
func TestSchemaApplyOutwaitsOverlappingLongReads(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=12") // readers, the apply and spares
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, _ := laterSchema(t, 1)

	defer overlappingLongReads(pool, "documents", 4, 1500*time.Millisecond)()

	const budget = 15 * time.Second
	applyCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	applied, err := ensureSchemaSQL(applyCtx, pool, changed)
	if err != nil || !applied {
		t.Fatalf("apply while documents is always read for 1.5 s at a time: applied %t after %.1f s, %v; want applied",
			applied, time.Since(start).Seconds(), err)
	}
	t.Logf("applied after %.1f s", time.Since(start).Seconds())
}

// overlappingLongReads keeps table read by readers transactions of hold
// each, started hold/readers apart, so that at any time one of them has more
// than hold-hold/readers left. It returns once every reader has started; the
// function it returns stops them and waits until they have ended.
func overlappingLongReads(pool *pgxpool.Pool, table string, readers int, hold time.Duration) func() {
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range readers {
		wg.Add(1)
		go func(offset time.Duration) {
			defer wg.Done()
			time.Sleep(offset)
			for {
				select {
				case <-stop:
					return
				default:
				}
				readLongAndCommit(ctx, pool, table, hold)
			}
		}(time.Duration(i) * hold / time.Duration(readers))
	}
	time.Sleep(hold) // every reader has started
	return func() {
		close(stop)
		wg.Wait()
	}
}

// readLongAndCommit reads table in a transaction that stays open for hold.
func readLongAndCommit(ctx context.Context, pool *pgxpool.Pool, table string, hold time.Duration) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read only
	if _, err := tx.Exec(ctx, "SELECT count(*) FROM "+table); err != nil {
		return
	}
	time.Sleep(hold)
}

// A schema apply must get through steady request traffic whose transactions
// take a users row and a document in both orders, and no request may fail
// (#240, #220). A try that meets a request in the opposite order gives up
// within half of deadlock_timeout; the next begins with the table it failed
// on and comes soon after, so the apply gets through long before its last
// resort.
func TestSchemaApplyGetsThroughSteadyRequestTraffic(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=12") // requests, the apply and spares
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, _ := laterSchema(t, 1)
	stop := requestTraffic(t, pool, 8, 10*time.Millisecond)

	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now()
	applied, err := ensureSchemaSQL(applyCtx, pool, changed)
	took := time.Since(start)
	for _, rerr := range stop() {
		t.Errorf("a request during the schema apply failed: %v", rerr)
	}
	if err != nil || !applied {
		t.Fatalf("apply under steady traffic: applied %t after %.1f s, %v; want applied", applied, took.Seconds(), err)
	}
	if took > 30*time.Second-schemaLastResort {
		t.Errorf("applied after %.1f s, in the last resort; want before it", took.Seconds())
	}
	t.Logf("applied after %.1f s", took.Seconds())
}

// When requests hold users and documents in both orders all the time, no
// attempt gets both without waiting for one while it holds the other, so the
// apply gets through only in its last resort, where it waits as before #220
// and a request may be the deadlock victim (#240): PostgreSQL breaks a
// cycle in the waiter whose deadlock_timeout runs out first, and the
// requests in the cycle began to wait well before the apply did, so its
// first last-resort attempt gets through and the apply itself never loses a
// deadlock there (#285).
//
// Overlapping 300 ms reads of users and documents keep the attempt's first
// table busy for at least 200 ms. Every request in a cycle with the apply
// has queued for that table by then, and none can start a transaction
// before the apply asks for its next table, so the order of the checks is
// set by that margin. Without it the apply got its first table within a
// few milliseconds, as soon as the short transactions holding it ended, and
// a request restarting or between its two locks closed the cycle within a
// few milliseconds of the apply's request, before or after it: which check
// ran first was up to the scheduler, and on a busy CI runner the apply lost
// most of its last-resort attempts and ran out of its budget (#285; see
// lockSchemaTables, "What this does not cover").
func TestSchemaApplyGetsThroughSaturatedTrafficAsALastResort(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=18") // requests, readers, the apply and spares
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	changed, _ := laterSchema(t, 1)
	logs := captureDefaultLog(t)
	defer overlappingLongReads(pool, "users", 3, 300*time.Millisecond)()
	defer overlappingLongReads(pool, "documents", 3, 300*time.Millisecond)()
	stop := requestTraffic(t, pool, 8, 0)

	budget := schemaLastResort + 3*time.Second
	applyCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	applied, err := ensureSchemaSQL(applyCtx, pool, changed)
	took := time.Since(start)
	for _, rerr := range stop() {
		if !hasSQLState(rerr, "40P01") {
			t.Errorf("a request during the schema apply failed: %v; want only deadlock victims", rerr)
		}
	}
	for _, lost := range lastResortDeadlocks(t, logs) {
		t.Errorf("a last-resort attempt was the deadlock victim: %v; want the requests in the cycle to be the victims", lost)
	}
	if err != nil || !applied {
		t.Fatalf("apply under saturated traffic: applied %t after %.1f s, %v; want applied", applied, took.Seconds(), err)
	}
	t.Logf("applied after %.1f s", took.Seconds())
}

// captureDefaultLog sends the default slog logger, which the schema apply
// logs its retries to, to a buffer as JSON (and to stderr) until the test
// ends. Tests that use it must not run in parallel.
func captureDefaultLog(t *testing.T) *logBuffer {
	t.Helper()
	logs := &logBuffer{}
	prev, prevOut, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(newLogger(io.MultiWriter(logs, os.Stderr)))
	t.Cleanup(func() {
		// Restoring the default handler does not undo the redirect of the
		// log package that SetDefault made.
		slog.SetDefault(prev)
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return logs
}

// lastResortDeadlocks returns the errors of the apply's retries that lost a
// deadlock (40P01) after it entered its last resort.
func lastResortDeadlocks(t *testing.T, logs *logBuffer) []string {
	t.Helper()
	var lost []string
	lastResort := false
	for _, rec := range logs.records(t) {
		msg, _ := rec["msg"].(string)
		errText, _ := rec["error"].(string)
		switch {
		case strings.HasPrefix(msg, "schema: still not applied"):
			lastResort = true
		case lastResort && msg == "schema: a table is busy; retrying" && strings.Contains(errText, "SQLSTATE 40P01"):
			lost = append(lost, errText)
		}
	}
	return lost
}

// requestTraffic runs workers that each lock their own users row and read
// their own document, half of them in each order, with pause between
// transactions, until the returned function is called. A worker whose
// transaction fails starts again; the function returns the failures.
func requestTraffic(t *testing.T, pool *pgxpool.Pool, workers int, pause time.Duration) func() []error {
	t.Helper()
	ctx := context.Background()
	stopped := make(chan struct{})
	var mu sync.Mutex
	var failures []error
	var wg sync.WaitGroup
	for i := range workers {
		user, doc := userAndDocument(t, pool, fmt.Sprintf("u%d", i))
		wg.Add(1)
		go func(usersFirst bool) {
			defer wg.Done()
			for {
				select {
				case <-stopped:
					return
				default:
				}
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					return requestLike(ctx, tx, usersFirst, user, doc)
				}); err != nil {
					mu.Lock()
					failures = append(failures, err)
					mu.Unlock()
				}
				time.Sleep(pause)
			}
		}(i%2 == 0)
	}
	time.Sleep(200 * time.Millisecond)
	return func() []error {
		close(stopped)
		wg.Wait()
		return failures
	}
}

// userAndDocument adds a user and a document of theirs.
func userAndDocument(t *testing.T, pool *pgxpool.Pool, name string) (user int64, doc string) {
	t.Helper()
	ctx := context.Background()
	if err := pool.QueryRow(ctx, "INSERT INTO users (username, password_hash) VALUES ($1, 'x') RETURNING id", name).Scan(&user); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "INSERT INTO documents (owner_id, title) VALUES ($1, 'd') RETURNING id::text", user).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	return user, doc
}

// requestLike locks a users row and reads a document in one of the two
// orders the app's requests use (lockUsage, then the document; or the
// document, then its owner as lockDocumentOwner does), with a little work
// in between.
func requestLike(ctx context.Context, tx pgx.Tx, usersFirst bool, user int64, doc string) error {
	type step struct {
		sql string
		arg any
	}
	steps := []step{
		{"SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE", user},
		{"SELECT 1 FROM documents WHERE id = $1::uuid FOR SHARE", doc},
	}
	if !usersFirst {
		steps[0], steps[1] = steps[1], steps[0]
	}
	steps = append(steps, step{"SELECT docs_count FROM user_usage WHERE user_id = $1", user})
	for _, s := range steps {
		if _, err := tx.Exec(ctx, s.sql, s.arg); err != nil {
			return err
		}
		time.Sleep(2 * time.Millisecond)
	}
	return nil
}

// The wait for an attempt's first table, which may outlast deadlock_timeout
// (#240), must not make a request the deadlock victim: the apply holds no
// table of the app then, so a request can only be queued behind it, and the
// deadlock check undoes such a cycle by letting the request ahead. Here one
// request holds documents and waits for a users row that another holds,
// which is queued for documents behind the apply.
func TestSchemaApplyFirstWaitMakesNoDeadlockVictim(t *testing.T) {
	pool := openPool(t, emptyDatabase(t)+"&pool_max_conns=10") // two requests, the apply and probes
	ctx := context.Background()
	if _, err := ensureSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, writer, doc := ownerWriterAndDocument(t, pool)
	changed, _ := laterSchema(t, 1)

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx) //nolint:errcheck // ended below
	if _, err := first.Exec(ctx, "SELECT 1 FROM documents WHERE id = $1::uuid FOR SHARE", doc); err != nil {
		t.Fatal(err)
	}
	applyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	applied := make(chan error, 1)
	go func() {
		_, err := applySchemaOnce(applyCtx, pool, changed, false, schemaLockPlan{first: "documents"})
		applied <- err
	}()
	waitForLockRequest(t, pool, "documents")

	second := make(chan error, 1)
	go func() {
		second <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE", writer); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "SELECT 1 FROM documents WHERE id = $1::uuid FOR SHARE", doc)
			return err
		})
	}()
	waitForTwoWaitersOn(t, pool, "documents", second)
	start := time.Now()
	if _, err := first.Exec(ctx, "SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE", writer); err != nil {
		t.Fatalf("the first request failed: %v; want no deadlock victim", err)
	}
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Fatalf("the first request waited only %s: no cycle was formed", waited)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second request failed: %v; want no deadlock victim", err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("apply: %v", err)
	}
}
