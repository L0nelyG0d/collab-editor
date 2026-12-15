package main

import (
	"context"
	"crypto/tls"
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
// such as "connection refused", a timeout, a DNS failure, a refused or
// unverified TLS connection) or the type of an error it does not know. The server's own log keeps the full message.
func migrateErrorSummary(err error) string {
	if err == nil {
		return ""
	}
	prefix, whole := ownErrorPrefix(err)
	if whole {
		return prefix
	}
	return prefix + migrateErrorCause(err)
}

// errNoSchemaVersion and errNoDatabaseURL are this package's only own leaf
// errors in the migrate path: the only ones whose whole text the summary may
// log.
var (
	errNoSchemaVersion = errors.New("apply schema: schema.sql has no \"-- schema-version: N\" line")
	errNoDatabaseURL   = errors.New("database config: DATABASE_URL is required")
)

// isOwnLeafError is true only for errNoSchemaVersion and errNoDatabaseURL
// themselves. Not errors.Is: a joined or multi-%w error that holds one of them
// would match and log the other errors' text.
func isOwnLeafError(err error) bool {
	return err == errNoSchemaVersion || err == errNoDatabaseURL
}

// ownErrorPrefix returns the text of the outer errors that this package wrote
// ("apply schema: ...", "database config: ...") up to the first error it did
// not, and whether the chain ended in one of this package's own leaf errors
// (then the text is the whole message). It fails closed: a leaf error whose
// text only looks like this package's (a %v wrap, errors.Join, two %w) adds
// nothing, so the summary falls back to the typed cause or its type.
//
// This package's own wraps in the migrate path must use a single %w for the
// cause and must not put any other error's text (%v, %s, .Error()) into the
// prefix: the prefix up to the wrapped error's text is copied as it is.
func ownErrorPrefix(err error) (string, bool) {
	var b strings.Builder
	for e := err; e != nil; e = errors.Unwrap(e) {
		if isOwnLeafError(e) {
			b.WriteString(e.Error())
			return b.String(), true
		}
		text := e.Error()
		if !strings.HasPrefix(text, "apply schema") && !strings.HasPrefix(text, "database config") {
			break
		}
		next := errors.Unwrap(e)
		if next == nil {
			break
		}
		own, ok := strings.CutSuffix(text, next.Error())
		if !ok {
			break
		}
		b.WriteString(own)
	}
	return b.String(), false
}

// migrateErrorCause describes the innermost cause from typed fields only.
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

// tlsRefusedText is pgconn's error when the server answers an SSLRequest with
// "N"; pgconn does not export it.
const tlsRefusedText = "server refused TLS connection"

// networkCause classifies a failed connection attempt without the address.
func networkCause(err error) string {
	var (
		errno   syscall.Errno
		dnsErr  *net.DNSError
		netErr  net.Error
		certErr *tls.CertificateVerificationError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timed out"
	case errors.As(err, &certErr):
		// The x509 error's text names the host; its type says enough.
		return fmt.Sprintf("TLS certificate verification failed (%T)", certErr.Err)
	case hasErrorText(err, tlsRefusedText):
		return tlsRefusedText
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	}
	return fmt.Sprintf("%T", innermost(err))
}

// hasErrorText is true when err or an error it wraps, through errors.Join
// and multi-%w too, has exactly the text want.
func hasErrorText(err error, want string) bool {
	if err == nil {
		return false
	}
	if err.Error() == want {
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return hasErrorText(e.Unwrap(), want)
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if hasErrorText(inner, want) {
				return true
			}
		}
	}
	return false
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
