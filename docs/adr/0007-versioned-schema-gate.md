# ADR-0007: Versioned schema gate instead of a migration tool

- Status: accepted
- Date: 2026-12
- Issues: #178, #196, #204, #205, #215, #220, #240

## Context
`schema.sql` is idempotent and was applied at every server start. Its DDL took locks on `documents` and `doc_updates` at every pod start, and during a rolling deploy or a rollback an older pod could re-apply an older file.

## Decision
`schema.sql` carries a `-- schema-version: N` line. `schema_version` stores the applied version and the file's SHA-256. A start (or `server migrate`) with the same version and hash, or an older version, changes nothing and takes no table lock. A newer version is applied under an advisory lock with short lock timeouts and retries, so readers are never queued long.

## Consequences
- Pod starts are cheap; rollbacks never undo newer DDL.
- Every schema change must raise the version; forgetting it is a known gap (#216).
- Schema changes stay additive and idempotent; no down migrations.

## Alternatives considered
- **golang-migrate or Atlas**: numbered up/down files, another dependency that needs approval, and the same lock questions.
- **Apply at every start**: the locking problem this ADR fixes.
