package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed db/schema.sql
var schemaSQL string

// schemaLockID serialises concurrent schema application (for example several
// pods starting together, or the migrate job and a pod).
const schemaLockID = 7_243_001

// schemaVersionDDL creates the table that records the hash of the schema.sql
// last applied. It holds one row: every write uses id = true. CREATE TABLE IF
// NOT EXISTS locks no other table.
const schemaVersionDDL = `CREATE TABLE IF NOT EXISTS schema_version (
    id         boolean     PRIMARY KEY DEFAULT true,
    hash       text        NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT now()
)`

var (
	errNotFound  = errors.New("not found")
	errConflict  = errors.New("conflict")
	errForbidden = errors.New("forbidden")
)

func schemaHash(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

// ensureSchema applies db/schema.sql unless the database already records its
// hash (#178). The check reads schema_version without any lock but its own
// ACCESS SHARE, so a pod that starts against a current schema touches no
// other table: schema.sql's ALTER TABLE, trigger and index statements lock
// documents and doc_updates even when there is nothing to change. It reports
// whether this call applied the schema.
func ensureSchema(ctx context.Context, db *pgxpool.Pool) (bool, error) {
	return ensureSchemaSQL(ctx, db, schemaSQL)
}

func ensureSchemaSQL(ctx context.Context, db *pgxpool.Pool, sql string) (bool, error) {
	hash := schemaHash(sql)
	var current string
	err := db.QueryRow(ctx, "SELECT hash FROM schema_version").Scan(&current)
	switch {
	case err == nil && current == hash:
		return false, nil
	case err != nil && !errors.Is(err, pgx.ErrNoRows) && !hasSQLState(err, "42P01"): // 42P01: no table yet
		return false, fmt.Errorf("apply schema: read version: %w", err)
	}
	return applySchemaSQL(ctx, db, sql, false)
}

// applySchema runs db/schema.sql in one transaction under an advisory lock,
// whatever schema_version says, and records its hash. Server starts use
// ensureSchema.
func applySchema(ctx context.Context, db *pgxpool.Pool) error {
	_, err := applySchemaSQL(ctx, db, schemaSQL, true)
	return err
}

// applySchemaSQL takes the advisory lock, re-checks the recorded hash unless
// force is set (another server may have applied the schema while this one
// waited), runs sql and records its hash, all in one transaction.
func applySchemaSQL(ctx context.Context, db *pgxpool.Pool, sql string, force bool) (bool, error) {
	hash := schemaHash(sql)
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockID); err != nil {
		return false, fmt.Errorf("apply schema: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, schemaVersionDDL); err != nil {
		return false, fmt.Errorf("apply schema: version table: %w", err)
	}
	if !force {
		var current string
		err := tx.QueryRow(ctx, "SELECT hash FROM schema_version").Scan(&current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("apply schema: read version: %w", err)
		}
		if current == hash {
			return false, tx.Commit(ctx)
		}
	}
	// Without arguments pgx uses the simple protocol, which accepts several
	// statements in one string.
	if _, err := tx.Exec(ctx, sql); err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_version (hash) VALUES ($1)
		ON CONFLICT (id) DO UPDATE SET hash = EXCLUDED.hash, applied_at = now()`, hash); err != nil {
		return false, fmt.Errorf("apply schema: record version: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("apply schema: %w", err)
	}
	return true, nil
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
