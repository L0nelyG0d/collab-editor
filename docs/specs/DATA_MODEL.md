# Data model

Version 1.1 · checked against branch `issue-193-job-queue` on 2026-12-16. Source of truth: [`backend/db/schema.sql`](../../backend/db/schema.sql) (schema version 3); the table list in [`_docs/plan.md`](../../_docs/plan.md) is checked against it by `TestSchemaMatchesPlan`.

## 1. Entities

```mermaid
erDiagram
  users ||--o{ documents : owns
  users ||--o{ doc_members : "is member"
  documents ||--o{ doc_members : "shared with"
  users ||--o{ access_requests : asks
  documents ||--o{ access_requests : "asked for"
  documents ||--o{ doc_updates : "update log"
  documents ||--o{ doc_versions : "saved versions"
  users ||--o{ doc_versions : authors
  users ||--|| user_usage : "usage counters"

  users {
    bigserial id PK
    text username UK
    text password_hash
    timestamptz created_at
  }
  documents {
    uuid id PK
    bigint owner_id FK
    text title
    bytea snapshot
    bigint snapshot_seq
    bigint last_seq
    bigint log_bytes
    bigint version_bytes
    text link_role "NULL, viewer, editor"
    timestamptz trashed_at
    timestamptz created_at
    timestamptz updated_at
  }
  doc_updates {
    uuid doc_id PK,FK
    bigint seq PK
    bytea data
  }
  doc_members {
    uuid doc_id PK,FK
    bigint user_id PK,FK
    text role "editor, viewer"
    bigint added_by FK
    timestamptz added_at
  }
  access_requests {
    uuid doc_id PK,FK
    bigint user_id PK,FK
    timestamptz created_at
  }
  doc_versions {
    bigserial id PK
    uuid doc_id FK
    text name
    bytea state
    bigint author_id FK
    timestamptz created_at
  }
  user_usage {
    bigint user_id PK,FK
    bigint docs_count
    bigint stored_bytes
  }
```

Service tables without relations: `rate_limits` (key, count, limit, reset_at), `jobs` (the background job queue: id, kind, unique_key, payload, state, attempts, max_attempts, run_at, locked_until, last_error, created_at, finished_at), `job_runs` (job, ran_at; kept only for the rollout of #193), `schema_version` (one row: version, hash, applied_at).

## 2. Tables

| Table | Holds | Key points |
|---|---|---|
| `users` | Accounts | `username` unique, `^[a-z0-9_-]{3,32}$`; bcrypt hash only |
| `documents` | One row per document | The owner is `owner_id`, never a member row. `snapshot` + `snapshot_seq` is the compacted Yjs state; `last_seq` is the last stored update. `link_role` is general access. `trashed_at` set = in the trash |
| `doc_updates` | Yjs update log after the snapshot | `(doc_id, seq)`; rows up to `snapshot_seq` are deleted by compaction |
| `doc_members` | Everyone except the owner | Role `editor` or `viewer`; who added them and when |
| `access_requests` | Pending requests from non-members | Dropped when the user becomes a member or the owner |
| `doc_versions` | Named versions | Opaque Yjs state; counted for the document's owner |
| `user_usage` | Per-owner counters | `docs_count`, `stored_bytes` kept by triggers |
| `rate_limits` | Fixed-window counters of login and register attempts | Shared by every pod; no password or token in a key |
| `jobs` | Background job queue (#193, `backend/jobs.go`) | Workers on every pod take ready rows with `FOR UPDATE SKIP LOCKED`; a taken job is `running` and leased until `locked_until`; a failed one goes back to `queued` after a backoff and is `dead` after `max_attempts`; `last_error` holds at most 1000 bytes of valid UTF-8 (#349). While a row with a `unique_key` exists, enqueueing that key again does nothing: the hourly purge (`purge_trash`) uses one key per hour |
| `job_runs` | Obsolete: the hourly purge's claim before #193 | Nothing new writes it; kept only so pods older than #193 keep working during a rollout. Dropped later (section 5) |
| `schema_version` | Applied schema version and SHA-256 | Gate for applying `schema.sql` ([ADR-0007](../adr/0007-versioned-schema-gate.md)) |

Indexes beyond the primary keys: `documents (owner_id)`, `documents (trashed_at)` partial, `doc_members (user_id)`, `doc_versions (doc_id, created_at DESC)`, `jobs (unique_key)` unique, `jobs (run_at)` partial (`queued` and `running` rows, the workers' poll).

## 3. Invariants

1. **Content is opaque.** `snapshot`, `doc_updates.data` and `doc_versions.state` are Yjs binary updates; the server never decodes them ([ADR-0001](../adr/0001-yjs-crdt-with-opaque-server-log.md)).
2. **The log is ordered.** For a document, `seq` values are increasing and unique; `snapshot_seq ≤ last_seq`; every row with `seq ≤ snapshot_seq` is covered by the snapshot.
3. **One owner.** Each document has exactly one owner in `owner_id`; the owner never has a `doc_members` row. A transfer moves the old owner to an editor membership in the same transaction.
4. **Roles are derived.** A visitor's role is the owner's, else the higher of the member role and `link_role`; link roles are never stored per visitor.
5. **Counters equal a recount.** `documents.log_bytes` equals the bytes of its log rows; `version_bytes` the bytes of its versions; `user_usage` the owner's document count and stored bytes (snapshots, logs, versions, trash included). Statement triggers keep them, with lock order users → documents → user_usage.
6. **Limits are read from counters**, so a live write checks storage in O(1) (#92, #180).

## 4. Lifecycle and retention

| Data | Kept until |
|---|---|
| Update log rows | Compaction after more than 200 rows past the snapshot |
| Trashed documents | 30 days after `trashed_at`, then purged with their rows (cascade) |
| `rate_limits` rows | End of their window; deleted by the hourly purge |
| `jobs` rows, `done` | 7 days after `finished_at` (`jobDoneRetention`); deleted by the hourly purge |
| `jobs` rows, `dead` | 30 days after `finished_at` (`jobDeadRetention`), time to read `last_error` ([alerts runbook](../../_docs/alerts.md)); deleted by the hourly purge |
| `jobs` rows, `queued` or `running` | Until a worker finishes them. A row of a kind no pod handles any more (after a rollback) is never deleted: delete it by hand |
| `job_runs` | Until the table is dropped (section 5); one row, never grows |
| Saved versions | Deleted by their author or the owner, or with the document |
| Cursors and presence | Never stored (relayed only) |
| Offline copy on a device | Until sign-out, session end or lost access, which clear it |

## 5. Changing the schema

Edit `backend/db/schema.sql` idempotently (`IF NOT EXISTS`, `ADD COLUMN IF NOT EXISTS`), raise the `-- schema-version: N` line, update the table list in `_docs/plan.md` and this file. The server applies a newer version at start under an advisory lock with short lock timeouts; an older file is never applied, so a rollback does not undo newer DDL.

**Dropping `job_runs`.** A later schema version (`DROP TABLE IF EXISTS job_runs`) removes it once no pod older than #193 can run: #193 is deployed to prod and dev and a rollback to an image before it is no longer planned. A pod older than #193 on that schema keeps serving, but its hourly purge fails and logs an error until it is replaced.

## Change log

- 1.0 (#268): first version.
- 1.1 (#193, #351): the `jobs` queue table, its retention, and `job_runs` marked obsolete with when it is dropped.
