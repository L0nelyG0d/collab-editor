package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
)

// migrateErrorSummary describes a failed `server migrate` without any text
// that pgx, the network or the database put into the error (#299). pgx names
// the host, user and database of a connection string it cannot parse or
// reach, and a PostgreSQL message, DETAIL or query can quote row data; the
// migrate Job's log is read by operators and kept by log shippers. The summary
// holds only this package's own error prefixes ("apply schema: lock
// documents: ") and typed facts: the SQLSTATE, severity and schema object
// names of a server error, the class of a connect failure (a system error
// such as "connection refused", a timeout, a DNS failure) or the type of an
// error it does not know. The server's own log keeps the full message.
func migrateErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	return ownErrorPrefix(err) + migrateErrorCause(err)
}

// ownErrorPrefix returns the text of the outer errors that this package wrote
// ("apply schema: ...", "database config: ...") up to the first error it did
// not, or the whole text when every error in the chain is its own.
func ownErrorPrefix(err error) string {
	var b strings.Builder
	for e := err; e != nil; e = errors.Unwrap(e) {
		text := e.Error()
		if !strings.HasPrefix(text, "apply schema") && !strings.HasPrefix(text, "database config") {
			break
		}
		next := errors.Unwrap(e)
		if next == nil {
			b.WriteString(text)
			break
		}
		own, ok := strings.CutSuffix(text, next.Error())
		if !ok {
			break
		}
		b.WriteString(own)
	}
	return b.String()
}

// migrateErrorCause describes the innermost cause from typed fields only; it
// is empty when the whole chain is this package's own text.
func migrateErrorCause(err error) string {
	var (
		pgErr    *pgconn.PgError
		parseErr *pgconn.ParseConfigError
		connErr  *pgconn.ConnectError
	)
	switch {
	case errors.As(err, &pgErr):
		cause := pgErrorSummary(pgErr)
		if errors.As(err, &connErr) {
			return "failed to connect: " + cause
		}
		return cause
	case errors.As(err, &parseErr):
		return "invalid DATABASE_URL"
	case errors.As(err, &connErr):
		return "failed to connect: " + networkCause(err)
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if errors.Unwrap(err) == nil && ownErrorPrefix(err) != "" {
		return ""
	}
	return fmt.Sprintf("%T", innermost(err))
}

// pgErrorSummary keeps the SQLSTATE, the severity and the names of schema
// objects of a server error; never its message, DETAIL, HINT, WHERE or
// query, which can hold row values or the user name.
func pgErrorSummary(e *pgconn.PgError) string {
	s := fmt.Sprintf("%s SQLSTATE %s", e.Severity, e.Code)
	for _, f := range []struct{ key, value string }{
		{"schema", e.SchemaName},
		{"table", e.TableName},
		{"column", e.ColumnName},
		{"data_type", e.DataTypeName},
		{"constraint", e.ConstraintName},
	} {
		if f.value != "" {
			s += fmt.Sprintf(" %s=%q", f.key, f.value)
		}
	}
	return s
}

// networkCause classifies a failed connection attempt without the address.
func networkCause(err error) string {
	var (
		errno  syscall.Errno
		dnsErr *net.DNSError
		netErr net.Error
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timed out"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	}
	return fmt.Sprintf("%T", innermost(err))
}

func innermost(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}
