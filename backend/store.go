package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed db/schema.sql
var schemaSQL string

// schemaLockID serialises concurrent schema application (for example several
// pods starting together, or the migrate job and a pod).
const schemaLockID = 7_243_001

// schemaLockTimeout bounds the table-lock waits of one schema apply attempt
// (#205, #215; see lockSchemaTables): an ALTER TABLE that waits for ACCESS
// EXCLUSIVE holds every later read and write of that table in a queue behind
// it, so the apply gives up after this long and rolls back. The attempt waits
// this long at most for its first table, which it asks for while it holds no
// table of the app (#240); once it holds one, its further waits end before
// half of the server's deadlock_timeout has passed since that first request
// (#220, see schemaLockBudget). An attempt that timed out on its first table
// (a transaction longer than schemaLockTimeout) is retried after
// schemaRetryBackoff, doubling up to schemaRetryMaxBackoff; one that failed
// on a later table is retried sooner, after schemaQuickRetry, beginning with
// that table (#240). Retries go on until the context ends: 30 s for a server
// start, migrateTimeout for "server migrate". In the last schemaLastResort
// before it ends, an attempt waits up to schemaLockTimeout with tables held,
// as before #220: a schema that is never applied is worse than a request
// that fails (see lockSchemaTables).
const (
	schemaLockTimeout     = 2 * time.Second
	schemaRetryBackoff    = time.Second
	schemaRetryMaxBackoff = 8 * time.Second
	schemaLastResort      = 10 * time.Second
)

// schemaVersionDDL creates the table that records the version and hash of the
// schema.sql last applied. It holds one row: every write uses id = true.
// These statements lock no other table. The ALTER TABLE adds the version
// column to a table created before #204, which recorded only the hash; its
// row then reads as version 0, older than any file.
const schemaVersionDDL = `CREATE TABLE IF NOT EXISTS schema_version (
    id         boolean     PRIMARY KEY DEFAULT true,
    version    integer     NOT NULL DEFAULT 0,
    hash       text        NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE schema_version ADD COLUMN IF NOT EXISTS version integer NOT NULL DEFAULT 0`

// schemaVersionLine is the line of schema.sql that numbers it. Every change
// to the file raises the number by one (#204).
var schemaVersionLine = regexp.MustCompile(`(?m)^-- schema-version: ([0-9]+)\s*$`)

var (
	errNotFound  = errors.New("not found")
	errConflict  = errors.New("conflict")
	errForbidden = errors.New("forbidden")
)

func schemaHash(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

// schemaFileVersion reads the "-- schema-version: N" line of a schema file.
func schemaFileVersion(sql string) (int, error) {
	m := schemaVersionLine.FindStringSubmatch(sql)
	if m == nil {
		return 0, errNoSchemaVersion
	}
	return strconv.Atoi(m[1])
}

// schemaState is what schema_version records; found is false before the first
// apply.
type schemaState struct {
	found   bool
	version int
	hash    string
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func readSchemaState(ctx context.Context, q rowQuerier) (schemaState, error) {
	var s schemaState
	err := q.QueryRow(ctx, "SELECT version, hash FROM schema_version").Scan(&s.version, &s.hash)
	switch {
	case err == nil:
		s.found = true
		return s, nil
	case errors.Is(err, pgx.ErrNoRows),
		hasSQLState(err, "42P01"), // no table yet
		hasSQLState(err, "42703"): // a table from before #204, without the version column
		return s, nil
	}
	return s, fmt.Errorf("apply schema: read version: %w", err)
}

// needsApply says whether a server whose file has this version and hash runs
// it against the recorded state. A newer file is applied; an older one never,
// so during a rollout or a rollback the old pods neither lock the tables again
// nor run their CREATE OR REPLACE FUNCTION over newer bodies (#204). At the
// same version a different hash is applied, as before #204, so a change whose
// author forgot to raise the version still reaches the database.
func needsApply(recorded schemaState, version int, hash string) bool {
	switch {
	case !recorded.found:
		return true
	case version != recorded.version:
		return version > recorded.version
	}
	return hash != recorded.hash
}

func logNewerSchema(recorded schemaState, version int) {
	if recorded.found && recorded.version > version {
		slog.Info("schema: the database is newer than this server's schema.sql; not applying it",
			slog.Int("database_version", recorded.version), slog.Int("file_version", version))
	}
}

// ensureSchema applies db/schema.sql unless the database already records it
// or a newer version (#178, #204). The check reads schema_version without any
// lock but its own ACCESS SHARE, so a pod that starts against a current schema
// touches no other table: schema.sql's ALTER TABLE, trigger and index
// statements lock documents and doc_updates even when there is nothing to
// change. It reports whether this call applied the schema.
func ensureSchema(ctx context.Context, db *pgxpool.Pool) (bool, error) {
	return ensureSchemaSQL(ctx, db, schemaSQL)
}

func ensureSchemaSQL(ctx context.Context, db *pgxpool.Pool, sql string) (bool, error) {
	version, err := schemaFileVersion(sql)
	if err != nil {
		return false, err
	}
	recorded, err := readSchemaState(ctx, db)
	if err != nil {
		return false, err
	}
	if !needsApply(recorded, version, schemaHash(sql)) {
		logNewerSchema(recorded, version)
		return false, nil
	}
	return applySchemaSQL(ctx, db, sql, false)
}

// applySchemaSQL runs applySchemaOnce until it does not fail on a busy table
// (55P03, lock_not_available) or a deadlock (40P01, #215) or ctx ends, so a
// schema change never keeps the readers of a table waiting longer than
// schemaLockTimeout at a time. Each attempt after a busy table begins with
// that table (#240).
func applySchemaSQL(ctx context.Context, db *pgxpool.Pool, sql string, force bool) (bool, error) {
	backoff := schemaRetryBackoff
	var plan schemaLockPlan
	for attempt := 1; ; attempt++ {
		if !plan.lastResort && lastResortDue(ctx) {
			plan.lastResort = true
			slog.Warn("schema: still not applied; the last tries wait for tables while they hold others, which can make a request the victim of a deadlock",
				slog.Int("attempt", attempt))
		}
		applied, err := applySchemaOnce(ctx, db, sql, force, plan)
		if !isLockConflict(err) {
			return applied, err
		}
		wait := backoff
		var busy *schemaLockError
		if errors.As(err, &busy) {
			plan.first = busy.table
		}
		if busy != nil && !busy.first {
			wait = busy.retry
		} else {
			backoff = min(2*backoff, schemaRetryMaxBackoff)
		}
		slog.Warn("schema: a table is busy; retrying",
			slog.Int("attempt", attempt), slog.Duration("backoff", wait), slog.Any("error", err))
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("apply schema: gave up after %d tries, tables stayed locked by other transactions: %w", attempt, err)
		case <-time.After(wait):
		}
	}
}

// schemaLockPlan is how an attempt takes its table locks (lockSchemaTables).
type schemaLockPlan struct {
	first      string // the table to lock first: the one the last attempt failed on
	lastResort bool   // wait schemaLockTimeout with tables held, as before #220
}

// lastResortDue reports whether ctx ends within schemaLastResort.
func lastResortDue(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) <= schemaLastResort
}

// applySchema runs db/schema.sql in one transaction under an advisory lock,
// whatever schema_version says, and records its version and hash. Server
// starts use ensureSchema.
func applySchema(ctx context.Context, db *pgxpool.Pool) error {
	_, err := applySchemaSQL(ctx, db, schemaSQL, true)
	return err
}

// applySchemaOnce takes the advisory lock, re-checks the recorded schema unless
// force is set (another server may have applied the same or a newer file while
// this one waited), runs sql and records its version and hash, all in one
// transaction. Only the advisory lock waits without a limit: that wait queues
// no reader. Every table lock waits at most schemaLockTimeout, as plan says
// (see lockSchemaTables).
func applySchemaOnce(ctx context.Context, db *pgxpool.Pool, sql string, force bool, plan schemaLockPlan) (bool, error) {
	version, err := schemaFileVersion(sql)
	if err != nil {
		return false, err
	}
	hash := schemaHash(sql)
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockID); err != nil {
		return false, fmt.Errorf("apply schema: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", schemaLockTimeout.Milliseconds())); err != nil {
		return false, fmt.Errorf("apply schema: lock_timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, schemaVersionDDL); err != nil {
		return false, fmt.Errorf("apply schema: version table: %w", err)
	}
	if !force {
		recorded, err := readSchemaState(ctx, tx)
		if err != nil {
			return false, err
		}
		if !needsApply(recorded, version, hash) {
			logNewerSchema(recorded, version)
			return false, tx.Commit(ctx)
		}
	}
	if err := lockSchemaTables(ctx, tx, plan); err != nil {
		return false, err
	}
	// Without arguments pgx uses the simple protocol, which accepts several
	// statements in one string.
	if _, err := tx.Exec(ctx, sql); err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_version (version, hash) VALUES ($1, $2)
		ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, hash = EXCLUDED.hash, applied_at = now()`,
		version, hash); err != nil {
		return false, fmt.Errorf("apply schema: record version: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	return true, nil
}

// lockSchemaTables takes ACCESS EXCLUSIVE on every existing table of the
// schema, except schema_version, before schema.sql runs, so the file's
// statements wait for no lock (#215). It takes them in name order, except
// that plan.first (the table the last attempt failed on) comes first. A
// failed attempt rolls back and releases everything, so reads and writes of
// a table never queue behind one attempt for longer than schemaLockTimeout
// (plus the run time of the DDL itself).
//
// The first table is asked for while the apply holds no table of the app,
// and it may wait schemaLockTimeout for it (#240). That wait closes no
// deadlock cycle PostgreSQL cannot undo: a request can only be queued behind
// it, and the deadlock check resolves such a cycle by letting the request
// ahead (the app's table locks do not conflict with each other) rather than
// by aborting anyone. So the apply outwaits a transaction of up to 2 s on its
// busiest table, and once its deadlock_timeout has passed it cancels an
// autovacuum that blocks it, as any lock waiter does (not one that prevents
// wraparound). That holds only while deadlock_timeout is under
// schemaLockTimeout (the default is 1 s): with 2 s or more the wait ends
// before the deadlock check runs, later tables wait less than half of it,
// and an autovacuum on any table then blocks every attempt (#248).
//
// Every later table waits only until budget (schemaLockBudget) has passed
// since the first was asked for, and with NOWAIT after that. This keeps a
// request from being the victim of a deadlock with the apply (#220). The
// apply then waits for a table while it holds others, and no order of tables
// avoids every request: lockUsage takes users before documents, the approval
// and lockDocumentOwner take documents before users, among others. Those
// orders are harmless among requests but any of them can close a cycle with
// the apply. PostgreSQL breaks a cycle in the first waiter whose
// deadlock_timeout runs out while the cycle exists, and a waiter checks only
// once per wait. A request that waits for the apply began after the apply
// asked for its first table, so its check runs at least deadlock_timeout
// after that; the budget is under half of it, so by then the apply has all
// its tables (it then waits for none of the app's) or has given up (55P03)
// and released them. Either way the cycle is gone, the request goes on, and
// the apply retries with the table it failed on first.
//
// What this does not cover:
//   - A request R whose wait for another transaction T began before the
//     attempt asked for its first table (#241). Its check comes earlier, and
//     R is the victim (40P01) when it comes while the apply waits for a table
//     R holds and T waits for a table the apply holds. That needs R to have
//     waited for T for more than deadlock_timeout minus the budget (over half
//     of deadlock_timeout) when the attempt began, so T must keep a lock R
//     waits for that long without waiting for the apply: a T that only waited
//     for an earlier attempt goes on at its rollback, and the next attempt
//     comes after schemaQuickRetry when a later table failed (at least half
//     of deadlock_timeout while that is 8 s or less, else at least 4 s) or
//     after schemaRetryBackoff (1 s at first) when the first table failed
//     (#248). The
//     app's request paths do not keep a lock that long (lockUsage reads
//     user_usage right after it locks the users row); a stalled client or a
//     new path that locks a row and then works for long can.
//   - The last resort (plan.lastResort, the last schemaLastResort of the
//     context): the budget is then schemaLockTimeout, as before #220, so
//     a request in a cycle with the apply can be the victim. Traffic that
//     always holds tables in both orders leaves no other way through. The
//     victim is the waiter whose check runs first, so the apply wins only
//     against requests that began to wait clearly before it asked for the
//     table. A request that closes the cycle after that (it held the table
//     and asked for one the apply holds only then), or a few milliseconds
//     before it, makes the apply the victim or not as the scheduler
//     decides; the attempt rolls back and is retried (#285). That is likely
//     when the apply gets its first table within milliseconds while short
//     requests keep starting: such traffic lets some last-resort attempts
//     through, not every one.
func lockSchemaTables(ctx context.Context, tx pgx.Tx, plan schemaLockPlan) error {
	rows, err := tx.Query(ctx, `SELECT quote_ident(relname) FROM pg_class
		WHERE relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema()) AND relkind IN ('r', 'p')
		AND relname <> 'schema_version' ORDER BY quote_ident(relname) = $1 DESC, relname`, plan.first)
	if err != nil {
		return fmt.Errorf("apply schema: list tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("apply schema: list tables: %w", err)
	}
	budget, deadlock, err := schemaLockBudget(ctx, tx)
	if err != nil {
		return err
	}
	if plan.lastResort {
		budget = schemaLockTimeout
	}
	start := time.Now()
	for i, table := range tables {
		wait := schemaLockTimeout // nothing of the app's is held yet
		if i > 0 {
			wait = time.Until(start.Add(budget))
		}
		if err := lockSchemaTable(ctx, tx, table, wait); err != nil {
			if !isLockConflict(err) {
				return fmt.Errorf("apply schema: lock %s: %w", table, err)
			}
			return &schemaLockError{table: table, first: i == 0, wait: wait, retry: schemaQuickRetry(deadlock), err: err}
		}
	}
	// Tables the file creates are new and locked by nobody else; keep a
	// bound on anything else it touches (no request holds such a lock, but a
	// deadlock there is still retried, 40P01).
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", schemaLockTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("apply schema: lock_timeout: %w", err)
	}
	return nil
}

// lockSchemaTable takes ACCESS EXCLUSIVE on table, waiting at most wait, or
// with NOWAIT when less than a millisecond is left. The timeout and the lock
// go in one round trip.
func lockSchemaTable(ctx context.Context, tx pgx.Tx, table string, wait time.Duration) error {
	stmt := "LOCK TABLE " + table + " IN ACCESS EXCLUSIVE MODE NOWAIT"
	if wait >= time.Millisecond {
		stmt = fmt.Sprintf("SET LOCAL lock_timeout = '%dms'; LOCK TABLE %s IN ACCESS EXCLUSIVE MODE", wait.Milliseconds(), table)
	}
	_, err := tx.Exec(ctx, stmt)
	return err
}

// schemaLockError is a busy table (55P03) or a deadlock (40P01) while an
// attempt takes its table locks.
type schemaLockError struct {
	table string
	first bool          // the attempt's first table, waited for holding nothing
	wait  time.Duration // how long it waited; 0 or less: NOWAIT
	retry time.Duration // the pause before the next attempt unless first
	err   error
}

func (e *schemaLockError) Error() string {
	how := "NOWAIT"
	if e.wait >= time.Millisecond {
		how = "lock_timeout " + e.wait.Round(time.Millisecond).String()
	}
	return fmt.Sprintf("apply schema: lock %s (%s): %v", e.table, how, e.err)
}

func (e *schemaLockError) Unwrap() error { return e.err }

// schemaLockBudget is how long one attempt may wait for table locks while it
// holds some, counted from its request for the first table:
// schemaLockTimeout, or less than half of deadlock_timeout where that is
// shorter (see lockSchemaTables). It also returns deadlock_timeout. Requests
// connect with the same role and database, so they run with the same
// deadlock_timeout.
func schemaLockBudget(ctx context.Context, tx pgx.Tx) (budget, deadlock time.Duration, err error) {
	var ms int64
	if err := tx.QueryRow(ctx, "SELECT setting::bigint FROM pg_settings WHERE name = 'deadlock_timeout'").Scan(&ms); err != nil {
		return 0, 0, fmt.Errorf("apply schema: deadlock_timeout: %w", err)
	}
	deadlock = time.Duration(ms) * time.Millisecond
	return min(schemaLockTimeout, deadlock/2-time.Millisecond), deadlock, nil
}

// schemaQuickRetry is the pause before the next attempt after one failed on
// a table other than its first (#240): a random time from h to 2h, where h
// is half of deadlock_timeout kept between 50 ms and 4 s. For a
// deadlock_timeout from 100 ms to 8 s that is half of it to all of it; above
// 8 s it is 4 to 8 s, less than half (#248). Every
// request that waited for the failed attempt goes on at its rollback; the
// pause lets those requests finish before the next attempt locks tables
// again (see lockSchemaTables, #241), and the randomness keeps attempts from
// meeting the same traffic each time.
func schemaQuickRetry(deadlock time.Duration) time.Duration {
	half := min(max(deadlock/2, 50*time.Millisecond), 4*time.Second)
	return half + rand.N(half)
}

// isLockConflict reports a busy table (55P03) or a deadlock (40P01): both end
// the attempt with nothing applied and are worth another try.
func isLockConflict(err error) bool {
	return hasSQLState(err, "55P03") || hasSQLState(err, "40P01")
}

func isUniqueViolation(err error) bool { return hasSQLState(err, "23505") }

func isForeignKeyViolation(err error) bool { return hasSQLState(err, "23503") }

func hasSQLState(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// createUser inserts a user; errConflict when the username is taken.
func createUser(ctx context.Context, db *pgxpool.Pool, username, hash string) (int64, error) {
	var id int64
	err := db.QueryRow(ctx,
		"INSERT INTO users (username, password_hash) VALUES ($1, $2) RETURNING id",
		username, hash).Scan(&id)
	if isUniqueViolation(err) {
		return 0, errConflict
	}
	return id, err
}

// userForLogin returns the id and password hash of username, or errNotFound.
func userForLogin(ctx context.Context, db *pgxpool.Pool, username string) (int64, string, error) {
	var id int64
	var hash string
	err := db.QueryRow(ctx, "SELECT id, password_hash FROM users WHERE username = $1", username).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", errNotFound
	}
	return id, hash, err
}

// userByID returns the User for id, or errNotFound.
func userByID(ctx context.Context, db *pgxpool.Pool, id int64) (User, error) {
	u := User{ID: id}
	err := db.QueryRow(ctx, "SELECT username, telegram_chat_id FROM users WHERE id = $1", id).Scan(&u.Username, &u.TelegramChatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, errNotFound
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

// setTelegramChatID sets or clears (when chatID is nil) the user's Telegram chat ID.
func setTelegramChatID(ctx context.Context, db *pgxpool.Pool, userID int64, chatID *string) error {
	tag, err := db.Exec(ctx, "UPDATE users SET telegram_chat_id = $2 WHERE id = $1", userID, chatID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	return nil
}

// userIDByName returns the id of username, or errNotFound.
func userIDByName(ctx context.Context, db *pgxpool.Pool, username string) (int64, error) {
	var id int64
	err := db.QueryRow(ctx, "SELECT id FROM users WHERE username = $1", username).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errNotFound
	}
	return id, err
}
