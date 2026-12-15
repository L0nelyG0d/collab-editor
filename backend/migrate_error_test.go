package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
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
		{"own error only", errNoSchemaVersion,
			`apply schema: schema.sql has no "-- schema-version: N" line`},
		{"no URL", errNoDatabaseURL, "database config: DATABASE_URL is required"},
		{"wrapped own error", fmt.Errorf("apply schema: %w", errNoSchemaVersion), `apply schema: apply schema: schema.sql has no "-- schema-version: N" line`},
		{"timeout", fmt.Errorf("apply schema: read version: %w", context.DeadlineExceeded), "apply schema: read version: timed out"},
		{"unknown error", fmt.Errorf("apply schema: %w", errors.New("dial owner@rds-host")), "apply schema: *errors.errorString"},
		{"foreign error first", fmt.Errorf("pool: %w", errors.New("user@example.com")), "*errors.errorString"},
		// Fails closed: an own-looking prefix is not enough to log a leaf
		// error's text, only this package's own sentinel errors are.
		{"%v wrap", fmt.Errorf("apply schema: read version: %v", data), "*errors.errorString"},
		{"own-looking leaf", errors.New("apply schema: lock user@example.com"), "*errors.errorString"},
		{"joined", errors.Join(errors.New("apply schema: read version"), data),
			`ERROR SQLSTATE 23505 schema="public" table="users" constraint="users_email_key"`},
		{"joined with an own error", errors.Join(errNoDatabaseURL, data),
			`ERROR SQLSTATE 23505 schema="public" table="users" constraint="users_email_key"`},
		{"two %w", fmt.Errorf("apply schema: %w: %w", errors.New("read version"), data),
			`ERROR SQLSTATE 23505 schema="public" table="users" constraint="users_email_key"`},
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

// TestMigrateErrorSummaryTLS: a TLS failure names its class, not the host
// that the server's certificate or the error text would name.
func TestMigrateErrorSummaryTLS(t *testing.T) {
	cases := []struct {
		name, sslmode, want string
		serve               func(net.Conn)
	}{
		{"server refused TLS", "require", "failed to connect: server refused TLS connection", func(c net.Conn) {
			_, _ = c.Write([]byte{'N'})
		}},
		{"certificate not trusted", "verify-full", "failed to connect: TLS certificate verification failed (x509.UnknownAuthorityError)", func(c net.Conn) {
			if _, err := c.Write([]byte{'S'}); err != nil {
				return
			}
			_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{selfSignedCert(t)}, MinVersion: tls.VersionTLS12}).Handshake()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close() //nolint:errcheck // test listener
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close() //nolint:errcheck // test connection
				// The SSLRequest: length and code, 8 bytes.
				if _, err := io.ReadFull(conn, make([]byte, 8)); err != nil {
					return
				}
				c.serve(conn)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			port := ln.Addr().(*net.TCPAddr).Port
			conn, err := pgconn.Connect(ctx, fmt.Sprintf("postgres://owner299user:pw299secret@127.0.0.1:%d/db299name?sslmode=%s&connect_timeout=10", port, c.sslmode))
			if err == nil {
				_ = conn.Close(ctx)
				t.Fatal("connected")
			}
			got := migrateErrorSummary(fmt.Errorf("apply schema: read version: %w", err))
			if want := "apply schema: read version: " + c.want; got != want {
				t.Errorf("summary = %q, want %q (error: %v)", got, want, err)
			}
			for _, leak := range []string{"owner299user", "pw299secret", "db299name", "127.0.0.1", "localhost"} {
				if strings.Contains(got, leak) {
					t.Errorf("summary %q holds %q", got, leak)
				}
			}
		})
	}
}

// selfSignedCert is a certificate for localhost that no client trusts.
func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(299),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
