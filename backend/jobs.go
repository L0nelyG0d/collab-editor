package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The background job queue (#193): a PostgreSQL table (jobs in
// db/schema.sql) and workers on every pod. It is the "async queue" of
// final-project-requirements.md §3.6: work that should not run in an HTTP
// request's goroutine is enqueued (in the request's own transaction if it
// wants to) and run later by a worker, with retries.
//
//   - Taking a job is one statement that selects a ready row with
//     FOR UPDATE SKIP LOCKED and marks it running, so two workers (on one pod
//     or on two) never take the same job, and they never wait for each other.
//   - A taken job is leased until locked_until (its handler's Timeout plus
//     jobLeaseMargin). A pod that dies holding it leaves the lease to run out;
//     then any worker takes the job again as its next attempt.
//   - A failed run goes back to "queued" after a backoff (jobBackoff); after
//     max_attempts attempts the job is "dead" and logged at error level.
//   - Every finishing statement names the attempt it finishes, so a worker
//     whose lease ran out cannot overwrite the result of the worker that took
//     the job after it.
//   - Delivery is at least once: a handler can run again after a crash
//     between its work and the "done" update, so handlers are idempotent.
//
// The transport is the database the app already uses: no new service, no
// new dependency, $0 (#193 option A).

const (
	jobWorkers      = 2                // jobs run at the same time per pod
	jobPollInterval = 5 * time.Second  // an idle worker looks for a job this often
	jobStopWait     = 5 * time.Second  // running jobs get this long to finish at shutdown
	jobLeaseMargin  = 30 * time.Second // lease = handler Timeout + this
	jobMaxAttempts  = 5                // default for enqueueOptions.MaxAttempts
	jobBackoffBase  = 10 * time.Second
	jobBackoffMax   = 30 * time.Minute
	jobErrorMax     = 1000 // bytes of the last error kept in jobs.last_error (see jobErrorText)
	// Finished rows are deleted by the hourly purge after these.
	jobDoneRetention = 7 * 24 * time.Hour
	jobDeadRetention = 30 * 24 * time.Hour
)

// job is one taken row of jobs.
type job struct {
	ID          int64
	Kind        string
	Payload     []byte // JSON
	Attempt     int    // 1 on the first run
	MaxAttempts int
}

// jobHandler runs the jobs of one kind.
type jobHandler struct {
	Run func(ctx context.Context, j job) error
	// Timeout bounds one run (its ctx); the lease is Timeout + jobLeaseMargin.
	Timeout time.Duration
}

// enqueueOptions are optional settings of enqueueJob.
type enqueueOptions struct {
	// UniqueKey: while a row with this key exists, enqueueing it again is a
	// no-op. Empty means no key.
	UniqueKey   string
	Delay       time.Duration // run no earlier than now (database clock) + Delay
	MaxAttempts int           // 0 means jobMaxAttempts
}

// enqueueJob adds a job of kind with payload (any JSON value; nil is {}).
// db may be the transaction of a request: the job then exists only if that
// transaction commits. created is false when opt.UniqueKey was taken.
func enqueueJob(ctx context.Context, db rowQuerier, kind string, payload any, opt enqueueOptions) (id int64, created bool, err error) {
	body := []byte("{}")
	if payload != nil {
		if body, err = json.Marshal(payload); err != nil {
			return 0, false, fmt.Errorf("enqueue %s: %w", kind, err)
		}
	}
	err = db.QueryRow(ctx, `INSERT INTO jobs (kind, unique_key, payload, max_attempts, run_at)
		VALUES ($1, NULLIF($2, ''), $3::jsonb, $4, now() + make_interval(secs => $5))
		ON CONFLICT (unique_key) DO NOTHING RETURNING id`,
		kind, opt.UniqueKey, string(body), maxAttempts(opt.MaxAttempts), opt.Delay.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("enqueue %s: %w", kind, err)
	}
	return id, true, nil
}

func maxAttempts(n int) int {
	if n <= 0 {
		return jobMaxAttempts
	}
	return n
}

// enqueuePeriodic enqueues one job of kind per period of the database clock,
// however many pods call it: the unique key names the period
// ("purge_trash@<unix time of the period's start>"). created is false when
// the period already has its job.
func enqueuePeriodic(ctx context.Context, db rowQuerier, kind string, period time.Duration) (created bool, err error) {
	var id int64
	err = db.QueryRow(ctx, `INSERT INTO jobs (kind, unique_key, max_attempts)
		VALUES ($1, $1 || '@' || extract(epoch FROM date_bin(make_interval(secs => $2), statement_timestamp(), timestamptz 'epoch'))::bigint, $3)
		ON CONFLICT (unique_key) DO NOTHING RETURNING id`,
		kind, period.Seconds(), jobMaxAttempts).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("enqueue %s: %w", kind, err)
	}
	return true, nil
}

// schedulePeriodic calls enqueuePeriodic now and every tick until ctx ends.
// tick is shorter than period, so each period gets its job soon after it
// starts even when pods start and stop.
func schedulePeriodic(ctx context.Context, db *pgxpool.Pool, kind string, period, tick time.Duration) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if _, err := enqueuePeriodic(ectx, db, kind, period); err != nil && ctx.Err() == nil {
			slog.Error("job schedule", slog.String("kind", kind), slog.Any("error", err))
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// jobQueue takes and runs the jobs of its handlers' kinds. A pod runs one
// (run); it takes no job of a kind it has no handler for, so pods of two
// versions can share the table during a rollout.
type jobQueue struct {
	db       *pgxpool.Pool
	handlers map[string]jobHandler
	workers  int
	poll     time.Duration
	stopWait time.Duration
	backoff  func(attempt int) time.Duration
}

func newJobQueue(db *pgxpool.Pool, handlers map[string]jobHandler) *jobQueue {
	return &jobQueue{db: db, handlers: handlers, workers: jobWorkers, poll: jobPollInterval,
		stopWait: jobStopWait, backoff: jobBackoff}
}

// jobBackoff is the wait after failed attempt n (1, 2, ...): 10 s doubling,
// at most 30 minutes.
func jobBackoff(attempt int) time.Duration {
	d := jobBackoffBase
	for i := 1; i < attempt && d < jobBackoffMax; i++ {
		d *= 2
	}
	return min(d, jobBackoffMax)
}

// takeJobSQL takes the oldest ready job of the given kinds: queued and due,
// or running with its lease over (its worker is gone). Each kind's lease
// length comes with it ($2). A job whose lease ran out on its last attempt is
// marked dead instead of run again; the caller sees state "dead".
const takeJobSQL = `WITH lease AS (
		SELECT * FROM unnest($1::text[], $2::float8[]) AS l(kind, secs)),
	next AS (
		SELECT j.id, lease.secs FROM jobs j JOIN lease USING (kind)
		WHERE j.state IN ('queued', 'running')
		  AND ((j.state = 'queued' AND j.run_at <= now()) OR (j.state = 'running' AND j.locked_until <= now()))
		ORDER BY j.run_at, j.id
		LIMIT 1
		FOR UPDATE OF j SKIP LOCKED)
	UPDATE jobs SET
		state = CASE WHEN jobs.attempts >= jobs.max_attempts THEN 'dead' ELSE 'running' END,
		attempts = least(jobs.attempts + 1, jobs.max_attempts),
		locked_until = CASE WHEN jobs.attempts >= jobs.max_attempts THEN NULL
			ELSE now() + make_interval(secs => next.secs) END,
		finished_at = CASE WHEN jobs.attempts >= jobs.max_attempts THEN now() END,
		last_error = CASE WHEN jobs.attempts >= jobs.max_attempts
			THEN 'lease expired on the last attempt (the worker stopped)' ELSE jobs.last_error END
	FROM next WHERE jobs.id = next.id
	RETURNING jobs.id, jobs.kind, jobs.payload::text, jobs.attempts, jobs.max_attempts, jobs.state`

// take takes one ready job. ok is false when there is none.
func (q *jobQueue) take(ctx context.Context) (j job, ok bool, err error) {
	kinds := make([]string, 0, len(q.handlers))
	leases := make([]float64, 0, len(q.handlers))
	for kind, h := range q.handlers {
		kinds = append(kinds, kind)
		leases = append(leases, (h.Timeout + jobLeaseMargin).Seconds())
	}
	for {
		var payload, state string
		err = q.db.QueryRow(ctx, takeJobSQL, kinds, leases).Scan(&j.ID, &j.Kind, &payload, &j.Attempt, &j.MaxAttempts, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return job{}, false, nil
		}
		if err != nil {
			return job{}, false, fmt.Errorf("take job: %w", err)
		}
		if state == "dead" {
			slog.Error("job dead", slog.String("kind", j.Kind), slog.Int64("job", j.ID),
				slog.Int("attempts", j.Attempt), slog.String("reason", "lease expired on the last attempt"))
			continue
		}
		j.Payload = []byte(payload)
		return j, true, nil
	}
}

// runOnce takes one ready job and runs it to the end. ran is false when no
// job was ready.
func (q *jobQueue) runOnce(ctx context.Context) (ran bool, err error) {
	j, ok, err := q.take(ctx)
	if err != nil || !ok {
		return false, err
	}
	q.execute(ctx, j)
	return true, nil
}

// run takes and runs jobs, at most q.workers at a time, until ctx ends. Then
// it takes no new job and gives the running ones q.stopWait to finish; the
// ones still running after that are cancelled and handed back to the queue
// without using up an attempt. run returns when no job of it runs any more.
func (q *jobQueue) run(ctx context.Context) {
	jobsCtx, cancelJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelJobs()
	slots := make(chan struct{}, q.workers)
	var wg sync.WaitGroup
	for q.waitSlot(ctx, slots) {
		// A take that has begun is not cancelled by the shutdown: its job
		// would stay leased until the lease runs out.
		tctx, cancel := context.WithTimeout(jobsCtx, 10*time.Second)
		j, ok, err := q.take(tctx)
		cancel()
		if !ok {
			<-slots
			if err != nil && ctx.Err() == nil {
				slog.Error("job queue", slog.Any("error", err))
			}
			q.idle(ctx)
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			q.execute(jobsCtx, j)
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(q.stopWait):
		cancelJobs()
		<-done
	}
}

// waitSlot waits for a free worker slot; false once ctx has ended.
func (q *jobQueue) waitSlot(ctx context.Context, slots chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case slots <- struct{}{}:
		if ctx.Err() != nil {
			<-slots
			return false
		}
		return true
	}
}

// idle waits one poll interval or until ctx ends.
func (q *jobQueue) idle(ctx context.Context) {
	t := time.NewTimer(q.poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// execute runs j's handler and records the outcome. ctx ending (shutdown)
// hands the job back instead of counting a failure.
func (q *jobQueue) execute(ctx context.Context, j job) {
	h := q.handlers[j.Kind]
	rctx, cancel := context.WithTimeout(ctx, h.Timeout)
	err := runHandler(rctx, h, j)
	cancel()
	// The outcome is written even when ctx has ended.
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer fcancel()
	switch {
	case err == nil:
		err = q.finish(fctx, j)
	case ctx.Err() != nil:
		err = q.release(fctx, j)
	default:
		err = q.fail(fctx, j, err)
	}
	if err != nil {
		slog.Error("job queue: record the outcome", slog.String("kind", j.Kind), slog.Int64("job", j.ID), slog.Any("error", err))
	}
}

// runHandler runs h for j; a panic becomes an error, so it is retried like one.
func runHandler(ctx context.Context, h jobHandler, j job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return h.Run(ctx, j)
}

// finish marks j done, unless its lease ran out and another worker took it.
func (q *jobQueue) finish(ctx context.Context, j job) error {
	_, err := q.db.Exec(ctx, `UPDATE jobs SET state = 'done', finished_at = now(), locked_until = NULL
		WHERE id = $1 AND state = 'running' AND attempts = $2`, j.ID, j.Attempt)
	return err
}

// release hands j back to the queue at shutdown; the attempt does not count.
func (q *jobQueue) release(ctx context.Context, j job) error {
	_, err := q.db.Exec(ctx, `UPDATE jobs SET state = 'queued', attempts = attempts - 1, locked_until = NULL, run_at = now()
		WHERE id = $1 AND state = 'running' AND attempts = $2`, j.ID, j.Attempt)
	return err
}

// fail records a failed attempt: queued again after the backoff, or dead
// after the last attempt.
func (q *jobQueue) fail(ctx context.Context, j job, cause error) error {
	msg := jobErrorText(cause)
	var state string
	err := q.db.QueryRow(ctx, `UPDATE jobs SET
			state = CASE WHEN attempts >= max_attempts THEN 'dead' ELSE 'queued' END,
			finished_at = CASE WHEN attempts >= max_attempts THEN now() END,
			run_at = now() + make_interval(secs => $3), locked_until = NULL, last_error = $4
		WHERE id = $1 AND state = 'running' AND attempts = $2 RETURNING state`,
		j.ID, j.Attempt, q.backoff(j.Attempt).Seconds(), msg).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // another worker took it after the lease ran out
	}
	if err != nil {
		return err
	}
	attrs := []any{slog.String("kind", j.Kind), slog.Int64("job", j.ID), slog.Int("attempt", j.Attempt),
		slog.Int("max_attempts", j.MaxAttempts), slog.String("error", msg)}
	if state == "dead" {
		slog.Error("job dead", attrs...)
	} else {
		slog.Warn("job failed; retrying", attrs...)
	}
	return nil
}

// jobErrorText is err's text as jobs.last_error stores it: at most
// jobErrorMax bytes, cut on a character boundary, with NUL and invalid UTF-8
// replaced by U+FFFD. A UTF8 database (RDS) refuses either, and the refused
// UPDATE would leave the attempt unrecorded until its lease ran out (#349).
func jobErrorText(err error) string {
	msg := strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "\uFFFD"), "\x00", "\uFFFD")
	if len(msg) > jobErrorMax {
		cut := jobErrorMax
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut]
	}
	return msg
}

// startJobs starts this pod's job queue and the hourly purge schedule. The
// returned channel closes once the queue has stopped after ctx ends.
func startJobs(ctx context.Context, db *pgxpool.Pool) <-chan struct{} {
	q := newJobQueue(db, map[string]jobHandler{purgeJob: purgeJobHandler(db)})
	go schedulePeriodic(ctx, db, purgeJob, purgeInterval, purgeScheduleTick)
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.run(ctx)
	}()
	return done
}
