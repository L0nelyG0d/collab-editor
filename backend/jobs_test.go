package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The job queue (#193, jobs.go). Each test uses its own job kind, and a
// queue takes only the kinds it has handlers for, so the tests share the
// jobs table without seeing each other's jobs.

// testJobKind returns a job kind no other test uses, and deletes its jobs
// when the test ends.
func testJobKind(t *testing.T, db *pgxpool.Pool) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	kind := "test-" + t.Name() + "-" + hex.EncodeToString(b)
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "DELETE FROM jobs WHERE kind = $1", kind) })
	return kind
}

// secondPod returns a second pool on the test database, as another pod.
func secondPod(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testDB(t)
	pool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type jobRow struct {
	State     string
	Attempts  int
	LastError *string
	Finished  bool
}

func readJob(t *testing.T, db *pgxpool.Pool, id int64) jobRow {
	t.Helper()
	var r jobRow
	if err := db.QueryRow(t.Context(), "SELECT state, attempts, last_error, finished_at IS NOT NULL FROM jobs WHERE id = $1", id).
		Scan(&r.State, &r.Attempts, &r.LastError, &r.Finished); err != nil {
		t.Fatal(err)
	}
	return r
}

// checkJob fails the test unless job id is in state after attempts, with
// finished_at set exactly when the state is final.
func checkJob(t *testing.T, db *pgxpool.Pool, id int64, state string, attempts int) jobRow {
	t.Helper()
	r := readJob(t, db, id)
	final := state == "done" || state == "dead"
	if r.State != state || r.Attempts != attempts || r.Finished != final {
		t.Errorf("job %d: %s after %d attempts (finished %v), want %s after %d", id, r.State, r.Attempts, r.Finished, state, attempts)
	}
	return r
}

// lastError is the job's last_error, "" when there is none.
func (r jobRow) lastError() string {
	if r.LastError == nil {
		return ""
	}
	return *r.LastError
}

// drain runs ready jobs one by one until none is ready, and returns how many ran.
func drain(t *testing.T, q *jobQueue) int {
	t.Helper()
	for n := 0; ; n++ {
		ran, err := q.runOnce(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !ran {
			return n
		}
		if n > 100 {
			t.Fatal("the queue keeps running jobs")
		}
	}
}

func mustEnqueue(t *testing.T, db *pgxpool.Pool, kind string, payload any, opt enqueueOptions) int64 {
	t.Helper()
	id, created, err := enqueueJob(t.Context(), db, kind, payload, opt)
	if err != nil || !created {
		t.Fatalf("enqueue: created=%v err=%v", created, err)
	}
	return id
}

func TestJobBackoff(t *testing.T) {
	t.Parallel()
	for attempt, want := range map[int]time.Duration{
		1: 10 * time.Second, 2: 20 * time.Second, 3: 40 * time.Second, 8: 1280 * time.Second,
		9: 30 * time.Minute, 50: 30 * time.Minute,
	} {
		if got := jobBackoff(attempt); got != want {
			t.Errorf("jobBackoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestEnqueueJob(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := t.Context()
	kind := testJobKind(t, db)

	// A unique key makes the second enqueue a no-op.
	first, created, err := enqueueJob(ctx, db, kind, map[string]int{"n": 1}, enqueueOptions{UniqueKey: kind + "-once"})
	if err != nil || !created {
		t.Fatalf("first enqueue: created=%v err=%v", created, err)
	}
	if _, created, err := enqueueJob(ctx, db, kind, nil, enqueueOptions{UniqueKey: kind + "-once"}); err != nil || created {
		t.Fatalf("second enqueue with the same key: created=%v err=%v, want a no-op", created, err)
	}
	// Enqueued in a transaction that rolls back: no job.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := enqueueJob(ctx, tx, kind, nil, enqueueOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// A delayed job is not ready yet.
	delayed := mustEnqueue(t, db, kind, nil, enqueueOptions{Delay: time.Hour})

	var ran []job
	q := newJobQueue(db, map[string]jobHandler{kind: {Timeout: time.Second, Run: func(_ context.Context, j job) error {
		ran = append(ran, j)
		return nil
	}}})
	if n := drain(t, q); n != 1 {
		t.Fatalf("%d jobs ran, want 1", n)
	}
	want := job{ID: first, Kind: kind, Payload: []byte(`{"n": 1}`), Attempt: 1, MaxAttempts: jobMaxAttempts}
	if got := ran[0]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("ran %+v, want %+v", got, want)
	}
	checkJob(t, db, first, "done", 1)
	checkJob(t, db, delayed, "queued", 0)
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE kind = $1", kind).Scan(&n); err != nil || n != 2 {
		t.Fatalf("jobs of the kind: %d (%v), want 2 (the done one and the delayed one)", n, err)
	}
}

// Two pods with four workers each work 200 jobs: every job runs exactly once.
func TestJobQueueTwoPodsNeverRunTheSameJob(t *testing.T) {
	t.Parallel()
	podA, podB := testDB(t), secondPod(t)
	kind := testJobKind(t, podA)
	const jobs = 200
	for i := range jobs {
		mustEnqueue(t, podA, kind, map[string]int{"n": i}, enqueueOptions{})
	}

	var mu sync.Mutex
	runs := make(map[int64]int)
	perPod := make([]int, 2)
	queue := func(pod *pgxpool.Pool, index int) *jobQueue {
		q := newJobQueue(pod, map[string]jobHandler{kind: {Timeout: 5 * time.Second, Run: func(_ context.Context, j job) error {
			time.Sleep(time.Millisecond) // overlap the workers
			mu.Lock()
			runs[j.ID]++
			perPod[index]++
			mu.Unlock()
			return nil
		}}})
		q.workers, q.poll = 4, 10*time.Millisecond
		return q
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for i, pod := range []*pgxpool.Pool{podA, podB} {
		q := queue(pod, i)
		wg.Go(func() { q.run(ctx) })
	}
	waitFor(t, 30*time.Second, func() bool {
		var done int
		if err := podA.QueryRow(t.Context(), "SELECT count(*) FROM jobs WHERE kind = $1 AND state = 'done'", kind).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done == jobs
	})
	cancel()
	wg.Wait()

	if len(runs) != jobs {
		t.Fatalf("%d distinct jobs ran, want %d", len(runs), jobs)
	}
	for id, n := range runs {
		if n != 1 {
			t.Errorf("job %d ran %d times, want 1", id, n)
		}
	}
	t.Logf("jobs run per pod: %v", perPod)
}

// While one worker runs a job, another worker does not take it, and does not
// wait for it either.
func TestJobQueueTakenJobIsNotTakenAgain(t *testing.T) {
	t.Parallel()
	podA, podB := testDB(t), secondPod(t)
	kind := testJobKind(t, podA)
	id := mustEnqueue(t, podA, kind, nil, enqueueOptions{})

	started, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	handler := jobHandler{Timeout: 10 * time.Second, Run: func(context.Context, job) error {
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	}}
	qa := newJobQueue(podA, map[string]jobHandler{kind: handler})
	qb := newJobQueue(podB, map[string]jobHandler{kind: handler})

	errc := make(chan error, 1)
	go func() {
		_, err := qa.runOnce(t.Context())
		errc <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if ran, err := qb.runOnce(ctx); err != nil || ran {
		t.Fatalf("second worker while the first runs the job: ran=%v err=%v, want no job at once", ran, err)
	}
	close(release)
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if r := readJob(t, podA, id); r.State != "done" || r.Attempts != 1 || runs.Load() != 1 {
		t.Fatalf("job %+v after %d runs, want done after 1 attempt", r, runs.Load())
	}
}

// retryHandler fails or panics as its job's payload says, and counts runs.
func retryHandler(t *testing.T, runs map[int64]int) jobHandler {
	var mu sync.Mutex
	return jobHandler{Timeout: time.Second, Run: func(_ context.Context, j job) error {
		mu.Lock()
		runs[j.ID]++
		n := runs[j.ID]
		mu.Unlock()
		if n != j.Attempt {
			t.Errorf("job %d: run %d reports attempt %d", j.ID, n, j.Attempt)
		}
		var mode string
		if err := json.Unmarshal(j.Payload, &mode); err != nil {
			return err
		}
		switch {
		case mode == "fail":
			return fmt.Errorf("boom %d", j.Attempt)
		case mode == "fail-once" && j.Attempt == 1:
			return errors.New("boom once")
		case mode == "panic-once" && j.Attempt == 1:
			panic("handler panicked")
		}
		return nil
	}}
}

// A failing job is retried and is dead after max_attempts; a job that fails
// once and then succeeds is done; a panic counts as a failure.
func TestJobQueueRetriesThenDead(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	kind := testJobKind(t, db)
	alwaysFails := mustEnqueue(t, db, kind, "fail", enqueueOptions{MaxAttempts: 3})
	failsOnce := mustEnqueue(t, db, kind, "fail-once", enqueueOptions{MaxAttempts: 3})
	panicsOnce := mustEnqueue(t, db, kind, "panic-once", enqueueOptions{MaxAttempts: 3})
	runs := make(map[int64]int)
	q := newJobQueue(db, map[string]jobHandler{kind: retryHandler(t, runs)})
	q.backoff = func(int) time.Duration { return 0 }
	drain(t, q)

	if r := checkJob(t, db, alwaysFails, "dead", 3); r.lastError() != "boom 3" || runs[alwaysFails] != 3 {
		t.Errorf("always failing job: last error %q after %d runs, want \"boom 3\" after 3", r.lastError(), runs[alwaysFails])
	}
	checkJob(t, db, failsOnce, "done", 2)
	checkJob(t, db, panicsOnce, "done", 2)
	if runs[failsOnce] != 2 || runs[panicsOnce] != 2 {
		t.Errorf("runs: failing once %d, panicking once %d; want 2 each", runs[failsOnce], runs[panicsOnce])
	}
}

// A failed job waits for its backoff (10 s after the first failure).
func TestJobQueueWaitsForBackoff(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	kind := testJobKind(t, db)
	id := mustEnqueue(t, db, kind, "fail", enqueueOptions{MaxAttempts: 3})
	q := newJobQueue(db, map[string]jobHandler{kind: retryHandler(t, make(map[int64]int))})
	if n := drain(t, q); n != 1 {
		t.Fatalf("%d runs, want 1: the failed job must wait for its backoff", n)
	}
	checkJob(t, db, id, "queued", 1)
	if wait := secondsUntil(t, db, "run_at", id); wait < 9*time.Second || wait > 10*time.Second {
		t.Errorf("next attempt in %v, want about 10s", wait)
	}
}

// expireLease ends job id's lease, as if its time had passed.
func expireLease(t *testing.T, db *pgxpool.Pool, id int64) {
	t.Helper()
	if _, err := db.Exec(t.Context(), "UPDATE jobs SET locked_until = now() - interval '1 second' WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
}

// deadWorkerQueues returns two pods' queues for kind; the handler records
// the attempts it runs.
func deadWorkerQueues(podA, podB *pgxpool.Pool, kind string, attempts *[]int) (dead, live *jobQueue) {
	handler := jobHandler{Timeout: time.Second, Run: func(_ context.Context, j job) error {
		*attempts = append(*attempts, j.Attempt)
		return nil
	}}
	return newJobQueue(podA, map[string]jobHandler{kind: handler}), newJobQueue(podB, map[string]jobHandler{kind: handler})
}

// A job whose worker died (its pod stopped) is taken again once its lease is
// over, and the dead worker's late outcome changes nothing.
func TestJobQueueRetriesJobOfDeadWorker(t *testing.T) {
	t.Parallel()
	podA, podB := testDB(t), secondPod(t)
	ctx := t.Context()
	kind := testJobKind(t, podA)
	id := mustEnqueue(t, podA, kind, nil, enqueueOptions{MaxAttempts: 2})
	var attempts []int
	dead, live := deadWorkerQueues(podA, podB, kind, &attempts)

	// Pod A takes the job and dies before it finishes.
	taken, ok, err := dead.take(ctx)
	if err != nil || !ok || taken.ID != id {
		t.Fatalf("take: %+v ok=%v err=%v", taken, ok, err)
	}
	want := time.Second + jobLeaseMargin
	if lease := secondsUntil(t, podA, "locked_until", id); lease < want-time.Second || lease > want {
		t.Errorf("lease %v, want about %v", lease, want)
	}
	if ran, err := live.runOnce(ctx); err != nil || ran {
		t.Fatalf("before the lease is over: ran=%v err=%v, want no job", ran, err)
	}
	expireLease(t, podA, id)
	if ran, err := live.runOnce(ctx); err != nil || !ran {
		t.Fatalf("after the lease is over: ran=%v err=%v, want the job taken again", ran, err)
	}
	checkJob(t, podA, id, "done", 2)
	if fmt.Sprint(attempts) != "[2]" {
		t.Fatalf("handler ran attempts %v, want [2]", attempts)
	}
	// The dead worker comes back late with a failure: nothing changes.
	if err := dead.fail(ctx, taken, errors.New("late")); err != nil {
		t.Fatal(err)
	}
	if r := checkJob(t, podA, id, "done", 2); r.lastError() != "" {
		t.Fatalf("after the late outcome: last error %q, want none", r.lastError())
	}
}

// A job whose worker died on its last attempt is dead, not run again.
func TestJobQueueDeadWorkerOnLastAttempt(t *testing.T) {
	t.Parallel()
	podA, podB := testDB(t), secondPod(t)
	ctx := t.Context()
	kind := testJobKind(t, podA)
	id := mustEnqueue(t, podA, kind, nil, enqueueOptions{MaxAttempts: 1})
	var attempts []int
	dead, live := deadWorkerQueues(podA, podB, kind, &attempts)
	if _, ok, err := dead.take(ctx); err != nil || !ok {
		t.Fatalf("take: ok=%v err=%v", ok, err)
	}
	expireLease(t, podA, id)
	if ran, err := live.runOnce(ctx); err != nil || ran {
		t.Fatalf("lease over on the last attempt: ran=%v err=%v, want no run", ran, err)
	}
	if r := checkJob(t, podA, id, "dead", 1); !strings.Contains(r.lastError(), "lease expired") || len(attempts) != 0 {
		t.Fatalf("last error %q, handler attempts %v; want a lease error and no run", r.lastError(), attempts)
	}
}

// At shutdown the queue takes no new job, lets a running job finish within
// stopWait, and hands a job still running after that back to the queue
// without using up an attempt.
func TestJobQueueStopsGracefully(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	kind := testJobKind(t, db)
	quick := mustEnqueue(t, db, kind, "quick", enqueueOptions{})
	stuck := mustEnqueue(t, db, kind, "stuck", enqueueOptions{})

	started := make(chan string, 2)
	q := newJobQueue(db, map[string]jobHandler{kind: {Timeout: time.Minute, Run: func(ctx context.Context, j job) error {
		var mode string
		if err := json.Unmarshal(j.Payload, &mode); err != nil {
			return err
		}
		started <- mode
		if mode == "quick" {
			time.Sleep(200 * time.Millisecond) // still running at the stop
			return nil
		}
		<-ctx.Done() // ignores the stop until it is cancelled
		return ctx.Err()
	}}})
	q.workers, q.poll, q.stopWait = 2, 10*time.Millisecond, 500*time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		q.run(ctx)
	}()
	<-started
	<-started
	begin := time.Now()
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after the stop")
	}
	if took := time.Since(begin); took < q.stopWait || took > q.stopWait+2*time.Second {
		t.Errorf("stop took %v, want about stopWait %v", took, q.stopWait)
	}
	// A job enqueued after the stop is not taken.
	later := mustEnqueue(t, db, kind, "quick", enqueueOptions{})
	if r := readJob(t, db, quick); r.State != "done" || r.Attempts != 1 {
		t.Errorf("job running at the stop: %+v, want done", r)
	}
	if r := readJob(t, db, stuck); r.State != "queued" || r.Attempts != 0 || r.LastError != nil {
		t.Errorf("job still running after stopWait: %+v, want queued again with no attempt used", r)
	}
	if r := readJob(t, db, later); r.State != "queued" {
		t.Errorf("job enqueued after the stop: %+v, want queued", r)
	}
}

// Many pods enqueue the hour's job at once: one job is created, keyed by the
// start of the hour on the database clock.
func TestEnqueuePeriodicOncePerPeriod(t *testing.T) {
	t.Parallel()
	podA, podB := testDB(t), secondPod(t)
	kind := testJobKind(t, podA)
	var created atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		pod := []*pgxpool.Pool{podA, podB}[i%2]
		wg.Go(func() {
			ok, err := enqueuePeriodic(t.Context(), pod, kind, time.Hour)
			if err != nil {
				t.Error(err)
			}
			if ok {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("%d enqueues created a job, want 1", created.Load())
	}
	var key string
	var hourStart bool
	if err := podA.QueryRow(t.Context(), `SELECT unique_key, split_part(unique_key, '@', 2)::bigint =
		extract(epoch FROM date_trunc('hour', now()))::bigint FROM jobs WHERE kind = $1`, kind).Scan(&key, &hourStart); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, kind+"@") || !hourStart {
		t.Fatalf("unique key %q, want %s@<start of the current hour>", key, kind)
	}
}

// The purge through the queue's own loops: the schedule enqueues the hour's
// purge, a worker runs it, the old trash is gone and the job is done.
//
// Not parallel: it purges every expired document and limiter row.
func TestPurgeJobRunsThroughQueue(t *testing.T) {
	env := newTestEnv(t)
	db := env.srv.DB
	cleanupPurgeJobs(t, db)
	c, _ := env.registered()
	doc := c.createDoc("Old trash")["id"].(string)
	if _, err := db.Exec(t.Context(), "UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", doc); err != nil {
		t.Fatal(err)
	}
	// Finished jobs past their retention are deleted by the purge too.
	kind := testJobKind(t, db)
	old := mustEnqueue(t, db, kind, nil, enqueueOptions{})
	if _, err := db.Exec(t.Context(), "UPDATE jobs SET state = 'done', finished_at = now() - interval '8 days' WHERE id = $1", old); err != nil {
		t.Fatal(err)
	}

	q := newJobQueue(db, map[string]jobHandler{purgeJob: purgeJobHandler(db)})
	q.poll = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { schedulePeriodic(ctx, db, purgeJob, purgeInterval, time.Hour) })
	wg.Go(func() { q.run(ctx) })
	waitFor(t, 10*time.Second, func() bool {
		var done bool
		if err := db.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = $1 AND state = 'done')", purgeJob).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	})
	cancel()
	wg.Wait()
	var docLeft, jobLeft bool
	if err := db.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM documents WHERE id = $1::uuid), EXISTS (SELECT 1 FROM jobs WHERE id = $2)",
		doc, old).Scan(&docLeft, &jobLeft); err != nil {
		t.Fatal(err)
	}
	if docLeft || jobLeft {
		t.Fatalf("after the purge job: old trash kept=%v, old finished job kept=%v; want both deleted", docLeft, jobLeft)
	}
}

// Retention of the jobs rows (DATA_MODEL.md 1.1, #351): done rows are kept 7
// days and dead rows 30 days after finished_at; queued and running rows are
// never purged, however old, even with a stray finished_at.
//
// Not parallel: it purges every expired document and limiter row.
func TestPurgeJobRetention(t *testing.T) {
	db := testDB(t)
	kind := testJobKind(t, db)
	rows := []struct {
		name, state, age string
		kept             bool
	}{
		{"done 7 d - 1 min", "done", "7 days - 1 minute", true},
		{"done 7 d + 1 min", "done", "7 days 1 minute", false},
		{"dead 8 d", "dead", "8 days", true},
		{"dead 30 d - 1 min", "dead", "30 days - 1 minute", true},
		{"dead 30 d + 1 min", "dead", "30 days 1 minute", false},
		{"queued 400 d", "queued", "400 days", true},
		{"running 400 d", "running", "400 days", true},
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = mustEnqueue(t, db, kind, nil, enqueueOptions{})
		if _, err := db.Exec(t.Context(), `UPDATE jobs SET state = $2,
			created_at = now() - $3::interval, run_at = now() - $3::interval,
			locked_until = CASE WHEN $2 = 'running' THEN now() - $3::interval END,
			finished_at = now() - $3::interval WHERE id = $1`, ids[i], r.state, r.age); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := purgeExpired(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		var state string
		err := db.QueryRow(t.Context(), "SELECT state FROM jobs WHERE id = $1", ids[i]).Scan(&state)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if r.kept {
				t.Errorf("%s: deleted by the purge, want kept", r.name)
			}
		case err != nil:
			t.Fatal(err)
		case !r.kept:
			t.Errorf("%s: kept (%s), want deleted by the purge", r.name, state)
		case state != r.state:
			t.Errorf("%s: state %s after the purge, want %s", r.name, state, r.state)
		}
	}
}

// startJobs (the wiring in run) stops when its context ends.
func TestStartJobsStops(t *testing.T) {
	db := testDB(t)
	cleanupPurgeJobs(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	done := startJobs(ctx, db)
	waitFor(t, 10*time.Second, func() bool {
		var n int
		if err := db.QueryRow(t.Context(), "SELECT count(*) FROM jobs WHERE kind = $1", purgeJob).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	})
	cancel()
	select {
	case <-done:
	case <-time.After(jobStopWait + 5*time.Second):
		t.Fatal("startJobs did not stop")
	}
}

// secondsUntil returns how long from now (database clock) until the job's
// column, a timestamp.
func secondsUntil(t *testing.T, db *pgxpool.Pool, column string, id int64) time.Duration {
	t.Helper()
	var secs float64
	if err := db.QueryRow(t.Context(), "SELECT extract(epoch FROM "+column+" - now())::float8 FROM jobs WHERE id = $1", id).Scan(&secs); err != nil {
		t.Fatal(err)
	}
	return time.Duration(secs * float64(time.Second))
}

// waitFor polls cond until it is true or the time is up.
func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %v", limit)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestJobErrorText(t *testing.T) {
	long := strings.Repeat("a", jobErrorMax-1)
	for _, c := range []struct{ in, want string }{
		{"short", "short"},
		{strings.Repeat("a", jobErrorMax+5), strings.Repeat("a", jobErrorMax)},
		{long + "Ж", long},         // a 2-byte rune across the cut
		{long[1:] + "😀", long[1:]}, // a 4-byte rune across the cut
		{strings.Repeat("Ж", jobErrorMax), strings.Repeat("Ж", jobErrorMax/2)}, // ends on a boundary
		{"a\x00b\xffc", "a\uFFFDb\uFFFDc"},
		{long + "\xff", long}, // replaced, and the replacement does not fit
	} {
		got := jobErrorText(errors.New(c.in))
		if !utf8.ValidString(got) || strings.ContainsRune(got, 0) || len(got) > jobErrorMax {
			t.Errorf("jobErrorText(%.20q...) = %d bytes, valid %v; want valid UTF-8 without NUL, at most %d bytes", c.in, len(got), utf8.ValidString(got), jobErrorMax)
		}
		if got != c.want {
			t.Errorf("jobErrorText(%.20q...) = %d bytes, want %d", c.in, len(got), len(c.want))
		}
	}
}

// utf8TestDB returns a pool on a new UTF8 database with the schema applied,
// dropped when the test ends. The default test cluster may be SQL_ASCII,
// which stores any bytes; RDS is UTF8 and refuses invalid UTF-8 and NUL.
// PgBouncer knows only its configured database, so the new one is reached on
// TEST_DATABASE_LISTEN_URL, the direct URL, when that is set
// (scripts/pgbouncer-test.sh), and on TEST_DATABASE_URL otherwise.
func utf8TestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testDB(t) // skips or fails as every database test does without a database
	direct := os.Getenv("TEST_DATABASE_LISTEN_URL")
	if direct == "" {
		direct = os.Getenv("TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(direct)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "test_utf8_" + hex.EncodeToString(b)
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name+" ENCODING 'UTF8' TEMPLATE template0"); err != nil {
		t.Fatalf("create a UTF8 database: %v", err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last in, first out: the pool closes before the drop.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	t.Cleanup(pool.Close)
	if _, err := ensureSchema(t.Context(), pool); err != nil {
		t.Fatalf("schema on %s: %v", name, err)
	}
	return pool
}

// #349: a failed attempt is recorded on a UTF8 database even when its error
// is cut inside a multi-byte character or holds NUL or invalid UTF-8: the job
// goes back to queued with its backoff and keeps a valid last_error.
func TestJobQueueRecordsUnstorableError(t *testing.T) {
	t.Parallel()
	db := utf8TestDB(t)
	kind := testJobKind(t, db)
	cases := []struct{ name, err, want string }{
		{"cut inside a character", strings.Repeat("a", jobErrorMax-1) + "Ж", strings.Repeat("a", jobErrorMax-1)},
		{"NUL", "bad\x00byte", "bad�byte"},
		{"invalid UTF-8", "bad\xffbyte", "bad�byte"},
	}
	ids := make(map[int64]int)
	for i := range cases {
		ids[mustEnqueue(t, db, kind, i, enqueueOptions{MaxAttempts: 2})] = i
	}
	q := newJobQueue(db, map[string]jobHandler{kind: {Timeout: time.Second, Run: func(_ context.Context, j job) error {
		return errors.New(cases[ids[j.ID]].err)
	}}})
	if n := drain(t, q); n != len(cases) {
		t.Fatalf("%d runs, want %d", n, len(cases))
	}
	for id, i := range ids {
		c := cases[i]
		r := checkJob(t, db, id, "queued", 1)
		if got := r.lastError(); got != c.want {
			t.Errorf("%s: last_error of %d bytes ending %q, want %d bytes ending %q",
				c.name, len(got), got[max(0, len(got)-12):], len(c.want), c.want[max(0, len(c.want)-12):])
		}
		if wait := secondsUntil(t, db, "run_at", id); wait < 9*time.Second || wait > 10*time.Second {
			t.Errorf("%s: next attempt in %v, want the 10s backoff (not the lease)", c.name, wait)
		}
	}
}
