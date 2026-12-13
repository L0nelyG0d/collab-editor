package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
