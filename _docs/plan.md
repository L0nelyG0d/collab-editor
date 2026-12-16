# collab-editor: plan

## What it is
A real-time collaborative document editor. Users register, create documents, share them and edit together with live cursors.
React + Vite + TypeScript, TipTap + Yjs; Go (`net/http`, `pgx`, `github.com/coder/websocket`); PostgreSQL.

Features: accounts; document CRUD; live co-editing with cursors; sharing with roles, link access for signed-in users, requests for access and ownership transfer; offline editing; version history; comments.
Out of scope: images and file uploads, folders, anonymous (signed-out) access, email, password reset, more than one server instance.

## Layout
`backend/` (Go API and sync server, `db/schema.sql`), `frontend/` (React SPA; `src/services`, `src/collab`), `e2e/` (Playwright), `scripts/`, `deploy/`, `.github/workflows/`, `_docs/`.

## Dependencies
Go: `pgx/v5`, `golang.org/x/crypto`, `golang-jwt/jwt/v5`, `coder/websocket`. npm: React, react-router-dom, free TipTap packages, yjs, y-protocols, y-indexeddb, lib0, Vite, TypeScript, vite-plugin-pwa, Vitest, Testing Library, Playwright.

## Tables (`backend/db/schema.sql`, idempotent, applied by the migrate Job before a rollout, checked at startup, #295)
| table | columns |
|---|---|
| users | id bigserial pk, username text unique, password_hash text, telegram_chat_id text null, created_at |
| documents | id uuid pk, owner_id fk users, title text, snapshot bytea null, snapshot_seq bigint default 0, last_seq bigint default 0, log_bytes bigint default 0, version_bytes bigint default 0, link_role text null in ('viewer','editor'), trashed_at null, created_at, updated_at |
| doc_updates | doc_id fk documents on delete cascade, seq bigint, data bytea, pk (doc_id, seq) |
| doc_members | doc_id fk cascade, user_id fk cascade, role text in ('editor','viewer'), added_by fk users null (on delete set null), added_at, pk (doc_id, user_id) |
| access_requests | doc_id fk cascade, user_id fk cascade, created_at, pk (doc_id, user_id) |
| doc_versions | id bigserial pk, doc_id fk cascade, name text, state bytea, author_id fk users, created_at |
| schema_version | id boolean pk default true, version integer, hash text, applied_at |
| user_usage | user_id pk fk users on delete cascade, docs_count bigint default 0, stored_bytes bigint default 0 |
| rate_limits | key text pk, count integer, limit integer, reset_at timestamptz |
| job_runs | job text pk, ran_at timestamptz |
| jobs | id bigserial pk, kind text, unique_key text null unique, payload jsonb, state text in ('queued','running','done','dead'), attempts integer, max_attempts integer, run_at timestamptz, locked_until timestamptz null, last_error text null, created_at, finished_at timestamptz null |
| join_pins | id bigserial pk, doc_id fk documents on delete cascade, seq bigint, until timestamptz |

The owner is `documents.owner_id`; `doc_members` holds everyone else. `schema_version` holds one row, the version (the `-- schema-version: N` line) and SHA-256 of the `schema.sql` last applied: a server start (or `server migrate`) that finds its own version and hash, or a newer version, changes nothing and locks no table (#178, #204). An older file is never applied, so old pods in a rollout or a rollback do not undo newer DDL. Every change to `schema.sql` raises the version by one: `TestSchemaVersionIsPinned` pins each version to its hash and fails a change that keeps the old number (#216).

`jobs` is the background job queue (#193, `backend/jobs.go`): workers on every pod take ready rows with `SELECT ... FOR UPDATE SKIP LOCKED`, a taken job is leased until `locked_until`, a failed one is retried with backoff and is `dead` after `max_attempts`; while a row with a `unique_key` exists, enqueueing that key again does nothing. Finished rows are deleted by the hourly purge: `done` after 7 days, `dead` after 30 days. `job_runs` was the hourly purge's claim before the queue (#183); nothing new writes it, it stays for older pods during a rollout and is dropped by a later schema version once #193 runs on prod and dev and a rollback to an image before it is no longer planned (`docs/specs/DATA_MODEL.md`, #351).

## Rules
- Username `^[a-z0-9_-]{3,32}$`. Password 8 to 72 bytes. Title 1 to 200 characters after trimming.
- Session: JWT in cookie `session` (HttpOnly, SameSite=Lax, Secure in production), 7 days.
- Writing requests with a body need `Content-Type: application/json`; a foreign `Origin` is rejected (403). Login and register are rate limited (429); the counters are in `rate_limits`, shared by every pod, and a database that cannot be reached refuses the attempt (503) before any password work.
- The database clock controls rate-limit windows and the hourly purge. Admission checks all keys before writing. New keys are refused with 429 if their bucket would exceed 256 live rows (256 buckets per database). Existing keys continue to work in full buckets; a row whose window is over no longer counts, and the hourly purge deletes it. Existing rows are retained when deploying the bound, so any previously oversized bucket drains as its rows expire.
- General access: a document is restricted (default: owner and members only) or open to anyone signed in who has the link, as viewer or editor (`link_role`). There is no anonymous access.
- The caller's role is derived on every request: owner, else the most permissive of their member role and the link role. A link role is never stored per visitor: link visitors are not members and do not see the document in their list.
- A user with no role (not owner, not a member, no link access) gets 404 for a document, never 403. A user with a role but not enough rights gets 403.
- Viewers read; editors read, edit, rename, save and restore versions, delete the versions they saved, comment; the owner also shares, deletes any version, sets general access, handles access requests, transfers ownership and deletes.
- Requesting access always answers 202 with no body, whether the document exists or not, so it reveals nothing a 404 would not.
- A pending request is dropped when the requester becomes a member (invite, role change) or the owner. Approving a request of someone who is already the owner or a member answers 409 and changes nothing.
- Deleting moves a document to the trash (`trashed_at`): for everyone, including the owner, it then answers 404, leaves every list and its sockets close with 4404. Only the owner sees it in the trash, restores it (members, link access and content intact) or deletes it for good. Trashed documents are purged after 30 days by the hourly purge job: every pod enqueues the job of the current hour (at startup and every 5 minutes), only the first enqueue of the hour creates it, and one worker of the cluster runs it (#193).
- The document list is paged (#179): `limit` documents per page (default 50, at most 100), in the same order as before paging (`updatedAt` desc, `createdAt` desc, id; trash: `trashedAt` desc, id). `next_cursor` is an opaque, signed keyset position (the sort key of the page's last row), bound to the caller, the view and the search; pass it back with the same `q` and `trashed`. A malformed, altered or foreign cursor, or a `limit` outside 1 to 100, answers 400. Keyset paging follows the sort key, not a snapshot: a document is never listed twice in one walk, but one edited while the list is being paged moves to the top, so if it was not reached yet the walk skips it and it shows at the top on the next load; new documents also show only on the next load. The list query is a `UNION ALL` of owned documents and memberships so each branch uses its index; the members branch looks each document up by primary key (a `LATERAL` subquery kept unflattened), so it never turns into a sequential scan of `documents` (#207). No index on `updated_at` or `last_seq` (every keystroke writes them), so every page reads all of the caller's memberships; the membership limit below bounds that. Older clients that ignore `next_cursor` see the first 50 documents until they reload the new app.
- Duplicating is open to anyone who can read a document: the copy belongs to the caller, is titled "Copy of <title>" (cut to 200 characters), is restricted, and takes the snapshot and update rows as they are (no members, versions or requests).
- Storage limits (temporary, configurable): 100 documents per owner, 50 saved versions per document, 200 MB per owner (snapshots, update log and versions). Membership limit (temporary, configurable, #207): a user is a member of at most 1,000 documents they do not own; sharing with them, approving their request or a transfer that keeps them as an editor past it answers 422, a role change of an existing member passes, and leaving a document makes room. Concurrent additions can pass it by the requests that race; users already past it keep their memberships. The trash counts until a document is deleted for good. Creating, copying, saving a version or transferring over a limit answers 422 with a message for the user; a transfer is judged by the new owner's limits. Deleting a version frees its count and bytes at once. Usage is read from per-owner counters (`user_usage`, with `documents.log_bytes` and `version_bytes`) that database triggers keep equal to a recount of the rows. A live write re-checks the writer's editing role and is refused with 4403 when it is gone. A version saved while a transfer runs waits for it and is judged by the owner who then stores it.
- Editors are trusted (#46). The server relays awareness and Yjs updates without interpreting them, so any member with the editor role can change the cursor name or colour shown to others, change comment authors, or store a malformed update or compaction that breaks the document. Viewers cannot write. Grant editing rights only to trusted people and use version history and restore to recover document content.
- AI actions (#264) call the Gemini API (`GEMINI_API_KEY`, optional `GEMINI_MODEL`, default `gemini-2.5-flash`) with only the text the caller sends; nothing is stored. Each try has a 10 s timeout; 429, 5xx, network errors and timeouts are retried twice with exponential backoff and jitter. After 5 failures in a row a circuit breaker refuses calls for 30 s, then lets one trial through. The endpoint returns 503 when there is no key, a provider call fails, or the breaker is open. An open breaker returns `{"error":"ai_unavailable"}`. A refused or empty answer returns 422. The answer is plain text. Tests use a local fake server, never the real API.
- Access-request notifications (#339) call the Telegram Bot API `sendMessage` (`TELEGRAM_BOT_TOKEN`, optional `TELEGRAM_API_BASE_URL`, default `https://api.telegram.org`) asynchronously after `POST /api/documents/{id}/access-requests` inserts a new row (`RowsAffected == 1`) and the owner has a linked `telegram_chat_id` (`PUT /api/me/telegram`, `^-?[0-9]{1,32}$`, empty or `null` unlinks). Each try has a 10 s timeout; 429, 5xx, network errors and timeouts are retried twice with exponential backoff and jitter; 5 consecutive failures open a 30 s circuit breaker. Without `TELEGRAM_BOT_TOKEN` notifications are a no-op; `requestAccess` always answers 202. Tests use a local fake server, never the real API.
- Errors are `{"error":"<message>"}`.
- Secrets come from environment variables (`DATABASE_URL`, `JWT_SECRET` of 32+ bytes); none is committed.

## REST API (full schemas in `openapi.yaml`)
| method and path | success | errors |
|---|---|---|
| GET /healthz | 200 `{"status":"ok"}` | 503 database down |
| POST /api/register `{username,password}` | 201 `{id,username}` + cookie | 400, 409, 429, 503 |
| POST /api/login `{username,password}` | 200 `{id,username}` + cookie | 400, 401, 429, 503 |
| POST /api/logout | 204 | 403 |
| GET /api/me | 200 `{id,username,telegramChatId?}` | 401 |
| PUT /api/me/telegram `{chatId}` (digits `^-?[0-9]{1,32}$`, empty or `null` unlinks) | 200 `{id,username,telegramChatId?}` | 400, 401 |
| GET /api/documents `?q=` (title search, at most 100 characters, valid UTF-8 without NUL) `?trashed=1` (own trash) `?limit=` (1 to 100, default 50) `?cursor=` | 200 `{documents:[Document],next_cursor?}` one page, newest `updatedAt` first (trash: most recently trashed first); `next_cursor` is absent on the last page | 400, 401 |
| POST /api/documents `{title}` | 201 Document | 400, 401, 422 |
| GET /api/documents/{id} | 200 Document | 401, 404 |
| PATCH /api/documents/{id} `{title}` | 200 Document | 400, 401, 403, 404 |
| DELETE /api/documents/{id} `?permanent=1` | 204; moves to the trash, or deletes for good with permanent=1 (also from the trash) | 401, 403, 404 |
| POST /api/documents/{id}/restore | 200 Document (owner, from the trash) | 401, 404, 409 |
| POST /api/documents/{id}/duplicate | 201 Document (a copy owned by the caller) | 401, 404, 422 |
| GET /api/documents/{id}/members | 200 `{members:[Member]}` owner first | 401, 404 |
| PUT /api/documents/{id}/members/{username} `{role}` | 200 Member | 400, 401, 403, 404, 422 |
| DELETE /api/documents/{id}/members/{username} | 204 (a member may remove themself) | 401, 403, 404 |
| PUT /api/documents/{id}/link-access `{role}` (viewer, editor or none) | 200 Document | 400, 401, 403, 404 |
| POST /api/documents/{id}/access-requests | 202, always (stored only for an existing document the caller is not in) | 401 |
| GET /api/documents/{id}/access-requests | 200 `{requests:[{username,requestedAt}]}` oldest first | 401, 403, 404 |
| POST /api/documents/{id}/access-requests/{username}/approve `{role}` | 200 Member | 400, 401, 403, 404, 409, 422 |
| DELETE /api/documents/{id}/access-requests/{username} | 204 (deny) | 401, 403, 404 |
| POST /api/documents/{id}/transfer `{username}` (an existing member) | 200 Document; the old owner becomes an editor | 400, 401, 403, 404, 422 |
| GET /api/documents/{id}/versions | 200 `{versions:[Version]}` newest first | 401, 404 |
| POST /api/documents/{id}/versions `{name,state}` (state base64) | 201 Version | 400, 401, 403, 404, 413, 422 |
| GET /api/documents/{id}/versions/{versionId} | 200 Version with `state` | 401, 404 |
| DELETE /api/documents/{id}/versions/{versionId} | 204; the owner deletes any version, an editor (member or link) only a version they saved | 401, 403, 404 |
| POST /api/documents/{id}/ai `{action,text}` (action summarize or improve; text 1 to 20,000 characters) | 200 `{text}`; editors and the owner; 20 per user and rate-limit window | 400, 401, 403, 404, 408, 413, 415, 422, 429, 503 |
| GET /api/documents/{id}/ws | 101 WebSocket | 401, 403 (origin), 404 |

Document = `{id,title,owner,role,linkRole,viaLink,createdAt,updatedAt,trashedAt}`; role is the caller's: owner, editor or viewer; linkRole is null (restricted), viewer or editor; viaLink is true when the role comes from the link; trashedAt is null except in the owner's trash.
Member = `{username,role,addedBy,addedAt}`; addedBy and addedAt are null for the owner.
Version = `{id,name,author,createdAt}`.

## Sync protocol (binary WebSocket frames; integers big-endian)
The first byte is the type. The server never decodes Yjs data.

| type | name | direction | payload |
|---|---|---|---|
| 0 | STATE | server to client | seq u64, update (snapshot first if present, then the log) |
| 1 | SYNC_DONE | server to client | last seq u64 |
| 2 | UPDATE | client to server | message id u32, update |
| 2 | UPDATE | server to other clients | seq u64, update |
| 3 | ACK | server to client | message id u32, seq u64 |
| 4 | AWARENESS | both | y-protocols awareness update, relayed, never stored |
| 5 | COMPACT_REQUEST | server to one writer | seq u64 |
| 6 | COMPACT | client to server | seq u64 (echoed), full state update |

- After SYNC_DONE the client sends, as an UPDATE, whatever it has that the server data lacks (this covers offline edits).
- An update is committed to the database, then acked and broadcast. Each room handles joins and updates in one order, so no client misses or reorders a row. If a room finds rows committed by another server process (another pod, or two pods overlapping during a deploy): with cross-pod fan-out on (`SYNC_FANOUT=postgres`, #184) it reads the missing rows from `doc_updates` by seq and sends them first, in order; without it, or when those rows were already compacted away, it closes the connections that miss them with 1001; they reconnect and resync.
- Multi-pod (#184, ADR `_docs/decisions/0001-capacity-100k.md`): rooms stay per pod. A pod announces each committed row (and its clients' AWARENESS, the last per client per flush) to the others with `pg_notify` on channel `collab_sync`, batched every 15 ms in its own transaction; rows over 2 KiB go as a reference `{doc, seq}`. Every pod LISTENs on one direct connection (`DATABASE_LISTEN_URL`). Notifications are hints: rows are always read or checked by seq against `doc_updates`, and after a listener reconnect or overflow every room catches up from the database; every 5 s each pod also checks its rooms against `documents.last_seq`. Payloads are signed with a key derived from `JWT_SECRET`, as any database session can NOTIFY (#356); each room takes hints from its own bounded queue, so a busy room delays only its document (#354); a graceful shutdown sends pending hints before the pool closes (#355). Access changes cross pods the same way (#185): after the REST change commits, the pod closes its own affected sockets and announces the change (member removed or role changed, link access, ownership transfer, deletion); every pod closes its sockets with the same rule. After a listener reconnect or an overflow, and when a failed flush resends a change, each room re-reads the role of each open socket in one query and closes those that changed. The database stays the authority: every write re-reads its writer's role in its own statement (#180), so a write after revocation is refused with 4403 and not stored even if the announcement never arrived.
- A join streams the stored state while the document keeps changing. Rows compacted during the join are replaced by the snapshot that took their place, so a STATE can carry a higher seq than the SYNC_DONE after it, which is the last seq when the join began. The UPDATEs written during the join follow SYNC_DONE, and those at or below that snapshot's seq repeat what it holds. So the client keeps the highest seq it has seen and must not treat a lower or repeated seq as an error; Yjs ignores updates it already has (#239).
- Compaction: when more than 200 rows follow the snapshot, one writer is asked; the server accepts COMPACT only for the seq it asked that connection for, then replaces the snapshot and deletes rows up to it in one transaction.
- Sockets use the derived role, link roles included. UPDATE or COMPACT from a viewer (member or link) closes the socket with 4403. A role change, removal, ownership transfer or change of general access closes, with 4403, the sockets whose role changes (a socket kept open takes the new membership role, so a later change of general access is judged by it); the client refetches the document and reconnects or leaves. Deletion (to the trash or for good) closes with 4404. These closes happen on every pod (#185); a user who lost access may still receive, on another pod, the updates committed before the announcement arrives there (about the 15 ms flush plus delivery; measured 2-16 ms with a 5 ms flush in tests), never write one. If the announcing pod crashes between its commit and its next flush, the announcement is lost: such a reader keeps receiving until it reconnects or tries to write. A frame over 1 MiB (COMPACT: 8 MiB) closes with 1009. A malformed frame closes with 1002. An UPDATE that does not fit the owner's storage is not stored and closes with 4422; the client keeps the change locally. Every UPDATE and COMPACT locks the owner's account and is checked against everything the owner stores, so writes in several rooms, on any server, are checked one after another and cannot pass the limit together. A COMPACT counts as growth what its state adds over the snapshot and the rows up to its seq; later rows stay and keep counting.

## Features in the UI
- Style: white page on light grey, one blue accent (#2563eb), system font, 6px radius, light theme, visible focus, labelled controls.
- Versions: save a named state; preview read-only; restore applies its content as a new edit.
- Comments: a TipTap mark stores the thread id; threads live in a `Y.Map` named `comments`.
- Dashboard: title search (debounced, through `?q=`); owners move documents to the trash after confirming; the Trash page (`/trash`) restores or deletes for good (confirmed) and says items go after 30 days; "Make a copy" on each row and in the editor's File menu opens the copy.
- Downloads: the editor's File menu writes the open document as Markdown or HTML in the browser from the editor JSON (text escaped, links only http/https/mailto); a print stylesheet prints the page alone.
- Offline: `y-indexeddb` per document and a PWA app shell; status shows offline, syncing or saved. Local data is cleared on logout and on lost access.
