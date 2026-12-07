package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed db/schema.sql
var schemaSQL string

// schemaLockID serialises concurrent schema application (for example several
// test packages or a restart overlapping the old process).
const schemaLockID = 7_243_001

var (
	errNotFound  = errors.New("not found")
	errConflict  = errors.New("conflict")
	errForbidden = errors.New("forbidden")
)

// applySchema runs db/schema.sql in one transaction under an advisory lock.
func applySchema(ctx context.Context, db *pgxpool.Pool) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockID); err != nil {
		return fmt.Errorf("apply schema: lock: %w", err)
	}
	// Without arguments pgx uses the simple protocol, which accepts several
	// statements in one string.
	if _, err := tx.Exec(ctx, schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return tx.Commit(ctx)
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
