package main

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

// A PgBouncer replica that stops (its preStop hook in the chart: a rollout, a
// node drain) fails no query of the app (#234). The app's pool, built like
// the app builds it (poolConfig with the DB_* variables the app chart sets on
// the PgBouncer route), runs transactions against two PgBouncer replicas
// while the first one runs the chart's preStop command. Every pooled
// connection starts on the first replica (the first host of the URL), as a
// pod's connections all land on one replica in the worst case.
//
// scripts/pgbouncer-test.sh stop sets PGBOUNCER_TEST_STOP_URL (both
// replicas, first host first, the app's URL parameters), PGBOUNCER_TEST_STOP
// (a script that runs the preStop command in the first replica and returns
// once it exits) and the DB_* variables.
func TestPgBouncerStopFailsNoQuery(t *testing.T) {
	url, stop := os.Getenv("PGBOUNCER_TEST_STOP_URL"), os.Getenv("PGBOUNCER_TEST_STOP")
	if url == "" || stop == "" {
		if knownSkip(t, t.Name()) {
			t.Skipf("PGBOUNCER_TEST_STOP_URL is not set: run scripts/pgbouncer-test.sh stop (listed in %s)", knownSkipsFile)
		}
		t.Fatalf("PGBOUNCER_TEST_STOP_URL is not set and %s is not listed in %s", t.Name(), knownSkipsFile)
	}
	settings, err := poolSettingsFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := poolConfig(url, settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pool: %d connections, lifetime %v (+%v jitter)", cfg.MaxConns, cfg.MaxConnLifetime, cfg.MaxConnLifetimeJitter)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	load := startTxLoad(pool, 3*int(cfg.MaxConns))
	time.Sleep(2 * time.Second)
	before, beforeTotal, beforeFailed := load.snapshot()
	if beforeFailed > 0 || len(before) != 1 {
		load.stop()
		t.Fatalf("before the stop: %d failed, transactions per replica %v; want none failed, all on the first replica", beforeFailed, before)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer stopCancel()
	start := time.Now()
	out, stopErr := exec.CommandContext(stopCtx, stop).CombinedOutput() //nolint:gosec // the test's own script
	took := time.Since(start)
	timedOut := stopCtx.Err() != nil
	time.Sleep(2 * time.Second) // traffic on the second replica
	load.stop()
	if timedOut {
		t.Fatalf("the stop did not finish within 3 minutes: %s", out)
	}
	t.Logf("stop took %v (%v): %s", took.Round(100*time.Millisecond), stopErr, out)

	after, total, _ := load.snapshot()
	t.Logf("transactions: %d before the stop %v, %d in all %v", beforeTotal, before, total, after)
	if len(after) < 2 {
		t.Errorf("no transaction reached the second replica after the stop: %v", after)
	}
	if len(load.failures) > 0 {
		t.Errorf("%d of %d transactions failed while a PgBouncer replica stopped, want 0; first: %v", len(load.failures), total, load.failures[0])
	}
}

// txLoad runs short transactions on a pool from several goroutines and counts
// them per PgBouncer replica (the connection's remote address).
type txLoad struct {
	pool     *pgxpool.Pool
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	mu       sync.Mutex
	served   map[string]int // successful transactions per replica
	failures []error
	total    int
}

func startTxLoad(pool *pgxpool.Pool, workers int) *txLoad {
	l := &txLoad{pool: pool, served: map[string]int{}}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	for range workers {
		l.wg.Go(func() {
			for l.ctx.Err() == nil {
				l.one()
			}
		})
	}
	return l
}

func (l *txLoad) one() {
	ctx := l.ctx
	var replica string
	conn, err := l.pool.Acquire(ctx)
	if err == nil {
		replica = conn.Conn().PgConn().Conn().RemoteAddr().String()
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			var n int
			if err := tx.QueryRow(ctx, "SELECT $1::int FROM pg_sleep(0.01)", 7).Scan(&n); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "SELECT 1")
			return err
		})
		conn.Release()
	}
	if ctx.Err() != nil {
		return // stopped by the test, not by PgBouncer
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total++
	if err != nil {
		l.failures = append(l.failures, err)
		return
	}
	l.served[replica]++
}

// snapshot returns the transactions per replica, the total and the failures so far.
func (l *txLoad) snapshot() (map[string]int, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.served), l.total, len(l.failures)
}

func (l *txLoad) stop() {
	l.cancel()
	l.wg.Wait()
}
