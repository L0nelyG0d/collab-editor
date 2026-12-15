package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// migrateChildEnv makes the test binary run main() as `server migrate`
// (TestMigrateFailureLogHidesConnectionDetails starts it as a child process).
const migrateChildEnv = "COLLAB_TEST_MIGRATE_CHILD"

// TestMigrateFailureLogHidesConnectionDetails runs the real `server migrate`
// against URLs that cannot be parsed or reached and checks that its log names
// neither the database host, nor the user, the password or the database
// (#299): the migrate Job's log is read by operators and kept by log
// shippers, and pgx writes host, user and database into its errors. The log
// still says what failed.
func TestMigrateFailureLogHidesConnectionDetails(t *testing.T) {
	if os.Getenv(migrateChildEnv) == "1" {
		os.Args = []string{"server", "migrate"}
		main()
		os.Exit(0)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	const (
		user     = "owner299user"
		password = "pw299secret"
		database = "db299name"
	)
	cases := []struct {
		name, url, host, want string
	}{
		// pgx: cannot parse `postgres://owner299user:xxxxx@...`
		{"unparsable", fmt.Sprintf("postgres://%s:%s@rds299host.example:notaport/%s", user, password, database), "rds299host",
			`"error":"database config: invalid DATABASE_URL"`},
		// pgx: failed to connect to `user=owner299user database=db299name`: 127.0.0.1:port (localhost): dial error
		{"unreachable", fmt.Sprintf("postgres://%s:%s@localhost:%d/%s?connect_timeout=5&sslmode=disable", user, password, closedPort, database), "localhost",
			`"error":"apply schema: read version: failed to connect: connection refused"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMigrateFailureLogHidesConnectionDetails$") //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), migrateChildEnv+"=1", "DATABASE_URL="+c.url)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			err := cmd.Run()
			if err == nil {
				t.Fatalf("migrate succeeded against %s; output:\n%s", c.name, out.String())
			}
			log := out.String()
			if !strings.Contains(log, `"msg":"migrate failed"`) {
				t.Fatalf("no migrate failed record; output:\n%s", log)
			}
			// Still says what failed.
			if !strings.Contains(log, c.want) {
				t.Errorf("the migrate failure log lacks %s; output:\n%s", c.want, log)
			}
			for _, secret := range []string{c.host, user, password, database, "127.0.0.1", "[::1]"} {
				if strings.Contains(log, secret) {
					t.Errorf("the migrate failure log holds %q; output:\n%s", secret, log)
				}
			}
		})
	}
}

// TestMigrateErrorSummaryDropsServerText: a PostgreSQL error keeps its
// SQLSTATE, severity and schema object names, never its message, DETAIL,
// HINT, WHERE or query, which can quote row values or the user (#299).
func TestMigrateErrorSummaryDropsServerText(t *testing.T) {
	data := &pgconn.PgError{
		Severity:       "ERROR",
		Code:           "23505",
		Message:        `could not create unique index "users_email_key" for user@example.com`,
		Detail:         "Key (email)=(user@example.com) already exists.",
		Hint:           "user@example.com",
		Where:          "SQL statement user@example.com",
		InternalQuery:  "SELECT 'user@example.com'",
		SchemaName:     "public",
		TableName:      "users",
		ConstraintName: "users_email_key",
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"server error in the schema", fmt.Errorf("apply schema: %w", data),
			`apply schema: ERROR SQLSTATE 23505 schema="public" table="users" constraint="users_email_key"`},
		{"lock error", fmt.Errorf("apply schema: gave up after 3 tries, tables stayed locked by other transactions: %w",
			&schemaLockError{table: "documents", err: fmt.Errorf("lock: %w", &pgconn.PgError{Severity: "ERROR", Code: "55P03", Message: "user@example.com"})}),
			`apply schema: gave up after 3 tries, tables stayed locked by other transactions: apply schema: lock documents (NOWAIT): ERROR SQLSTATE 55P03`},
		{"own error only", errors.New("apply schema: schema.sql has no \"-- schema-version: N\" line"),
			`apply schema: schema.sql has no "-- schema-version: N" line`},
		{"no URL", errors.New("database config: DATABASE_URL is required"), "database config: DATABASE_URL is required"},
		{"timeout", fmt.Errorf("apply schema: read version: %w", context.DeadlineExceeded), "apply schema: read version: timed out"},
		{"unknown error", fmt.Errorf("apply schema: %w", errors.New("dial owner@rds-host")), "apply schema: *errors.errorString"},
		{"foreign error first", fmt.Errorf("pool: %w", errors.New("user@example.com")), "*errors.errorString"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := migrateErrorSummary(c.err)
			if got != c.want {
				t.Errorf("summary = %q, want %q", got, c.want)
			}
			for _, leak := range []string{"user@example.com", "owner", "rds-host"} {
				if strings.Contains(got, leak) {
					t.Errorf("summary %q holds %q", got, leak)
				}
			}
		})
	}
}
