package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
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

// schemaLockTimeout bounds all the waits of one schema apply attempt for
// table locks together (#205, #215; see lockSchemaTables), and less than half
// the server's deadlock_timeout (1 s by default, so 500 ms) where that is
// shorter (#220). An ALTER TABLE that waits for ACCESS EXCLUSIVE holds every
// later read and write of that table in a queue behind it, so the apply gives
// up after this long, rolls back and tries again after schemaRetryBackoff
// (doubling up to schemaRetryMaxBackoff) until its context ends: 30 s for a
// server start, migrateTimeout for "server migrate".
const (
	schemaLockTimeout     = 2 * time.Second
	schemaRetryBackoff    = time.Second
	schemaRetryMaxBackoff = 8 * time.Second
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
		return 0, errors.New("apply schema: schema.sql has no \"-- schema-version: N\" line")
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
// (55P03, lock_not_available) or a deadlock (40P01, #215) or ctx ends, so a schema change never keeps the
// readers of a table waiting longer than schemaLockTimeout at a time.
func applySchemaSQL(ctx context.Context, db *pgxpool.Pool, sql string, force bool) (bool, error) {
	backoff := schemaRetryBackoff
	for attempt := 1; ; attempt++ {
		applied, err := applySchemaOnce(ctx, db, sql, force)
		if !isLockConflict(err) {
			return applied, err
		}
		slog.Warn("schema: a table is busy; retrying",
			slog.Int("attempt", attempt), slog.Duration("backoff", backoff), slog.Any("error", err))
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("apply schema: gave up after %d tries, tables stayed locked by other transactions (lock_timeout %s): %w",
				attempt, schemaLockTimeout, err)
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, schemaRetryMaxBackoff)
	}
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
// no reader. Every table lock waits at most schemaLockTimeout.
func applySchemaOnce(ctx context.Context, db *pgxpool.Pool, sql string, force bool) (bool, error) {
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
	if err := lockSchemaTables(ctx, tx); err != nil {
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
// schema, except schema_version, in name order before schema.sql runs, so the
// file's statements wait for no lock (#215). All the waits together are
// bounded by schemaLockBudget: before each table the lock_timeout is set to
// what is left of it, and NOWAIT is used once nothing is left. A failed
// attempt rolls back and releases everything, so reads and writes of a table
// never queue behind the apply for longer than the budget in total (plus the
// run time of the DDL itself).
//
// The budget is also what keeps a request from being the victim of a
// deadlock with the apply (#220). The apply waits for one table while it
// holds others, and no order of tables avoids every request: lockUsage takes
// users before documents, the approval and lockDocumentOwner take documents
// before users, among others. Those orders are harmless among requests (their
// table locks do not conflict with each other) but any of them can close a
// cycle with the apply. PostgreSQL breaks a cycle in the first waiter whose
// deadlock_timeout runs out while the cycle exists, and a session checks only
// once. A request can only wait for the apply after the apply asked for its
// first table, so its check runs at least deadlock_timeout after that; the
// budget is under half of it, so by then the apply has all its tables (it
// then waits for none of the app's) or has given up (55P03) and released
// them. Either way the cycle is gone, the request goes on, and the apply
// retries. Its own waits are shorter than deadlock_timeout too, so the lock
// phase ends with 55P03, never 40P01.
func lockSchemaTables(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT quote_ident(relname) FROM pg_class
		WHERE relnamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema()) AND relkind IN ('r', 'p')
		AND relname <> 'schema_version' ORDER BY relname`)
	if err != nil {
		return fmt.Errorf("apply schema: list tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("apply schema: list tables: %w", err)
	}
	budget, err := schemaLockBudget(ctx, tx)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(budget)
	for _, table := range tables {
		stmt := "LOCK TABLE " + table + " IN ACCESS EXCLUSIVE MODE"
		if left := time.Until(deadline); left >= time.Millisecond {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", left.Milliseconds())); err != nil {
				return fmt.Errorf("apply schema: lock_timeout: %w", err)
			}
		} else {
			stmt += " NOWAIT"
		}
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("apply schema: lock %s: %w", table, err)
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

// schemaLockBudget is how long one attempt may wait for table locks in total:
// schemaLockTimeout, or less than half of deadlock_timeout where that is
// shorter (see lockSchemaTables). Requests connect with the same role and
// database, so they run with the same deadlock_timeout.
func schemaLockBudget(ctx context.Context, tx pgx.Tx) (time.Duration, error) {
	var ms int64
	if err := tx.QueryRow(ctx, "SELECT setting::bigint FROM pg_settings WHERE name = 'deadlock_timeout'").Scan(&ms); err != nil {
		return 0, fmt.Errorf("apply schema: deadlock_timeout: %w", err)
	}
	return min(schemaLockTimeout, time.Duration(ms)*time.Millisecond/2-time.Millisecond), nil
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

// usernameByID returns the username of user id, or errNotFound.
func usernameByID(ctx context.Context, db *pgxpool.Pool, id int64) (string, error) {
	var name string
	err := db.QueryRow(ctx, "SELECT username FROM users WHERE id = $1", id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNotFound
	}
	return name, err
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
