# collab-editor

A real-time collaborative document editor. People sign up, create documents, share them with editors and viewers, and write together with live cursors, each person in their own ink. Edits made offline merge when the connection comes back. Documents keep named versions and comment threads.

Live: https://collabeditor.com

- API: https://api.collabeditor.com (the same production app)
- Dev: https://dev.collabeditor.com (the `collab-dev` release, its own database)
- Observability: https://obs.collabeditor.com (redirects to the CloudWatch RED dashboard; AWS console login)

The course originally requested a .kz domain. On 14 December 2026 the instructor approved .com for this project ([_docs/rules.md, section 3](_docs/rules.md)).

How the hostnames are routed: `_docs/deploy.md`, "Hostnames".

The stack:
- **Frontend:** React, Vite, TypeScript, TipTap and Yjs.
- **Backend:** Go (`net/http`, `pgx`, `coder/websocket`).
- **Database:** PostgreSQL 16.

## Features

- **Accounts:** register, log in and log out. The session is a JWT in an HttpOnly cookie, and log in and register are rate limited.
- **Documents:** create, rename and delete documents, with a dashboard of your own and shared documents, newest edit first.
- **Sharing:** the owner invites people as editors or viewers, changes their roles and removes them; members can leave. Viewers get a read-only editor, and the server closes any socket that tries to write.
- **Live co-editing:** a TipTap editor bound to Yjs through a custom provider. Carets, selections and names appear in each person's ink, and a tick in the margin marks the line each person is on.
- **Status:** shows offline, syncing or saved. The connection retries with backoff.
- **Offline:**
  - each opened document is kept in IndexedDB;
  - a PWA app shell lets the app reload without a connection;
  - local data is cleared on log out and when access is lost.
- **Version history:**
  - save the current text under a name, list versions, preview them read-only;
  - restore applies a version as a normal edit, after keeping the current text as "Before restoring …".
- **Comments:** comment on a selection, reply and resolve, synced live; viewers read only.
- **Compaction:** the server keeps the update log bounded by asking a writer for a snapshot.

## Quick start

You need Go 1.26, Node 22 and PostgreSQL 16 (`initdb`, `pg_ctl`). On macOS, `brew install postgresql@16` is enough; the scripts find it.

```sh
make setup   # go mod download, npm ci in frontend/
make dev     # backend on :8080 and Vite on :5173 (open http://localhost:5173)
make test    # backend tests with -race against a throwaway database, then the frontend tests
```

`make dev` and `make test` start a throwaway PostgreSQL cluster in the git-ignored `.pgtest/` folder, on port 54330 by default. Use another port with `PGTEST_PORT=54342 make test`.

| Command | What it does |
|---|---|
| `make setup` | Installs the Go modules and the npm packages |
| `make dev` | Runs the backend against the `collab_dev` database and the Vite dev server; Ctrl-C stops both |
| `make test` | `go test -race ./...` with `TEST_DATABASE_URL`, then `npm test` |
| `make testdb`, `make testdb-stop`, `make testdb-reset` | Start, stop or wipe the local cluster |
| `make test-scripts` | Tests the scripts above on their own cluster (port 54339) |
| `make test-pgbouncer` | Runs the backend suite through the pinned PgBouncer image in transaction mode in front of the local cluster, plus the PgBouncer chart and runtime-Secret checks (`scripts/pgbouncer-test.sh`; needs Docker with host networking and Helm). PgBouncer listens on `PGBOUNCER_TEST_PORT`, default 6432 |
| `make up`, `make down` | Run the app image and PostgreSQL with Docker Compose on http://localhost:8080. The first run creates a git-ignored `.env` with random secrets |
| `make image` | Builds the container image `collab-editor:local` |

Frontend only, from `frontend/`:
- `npm run dev`, `npm test`, `npm run build`, `npm run typecheck`;
- `npm run preview` serves the production build, behind the same `/api` proxy.

`make e2e` builds the app, serves it on port 18765 and runs the Playwright flows in `e2e/` against the local cluster. The E2E workflow runs the same on every push to `main`.

## Configuration

Configuration is read from the environment, never from committed files.

| Variable | Used by | Meaning |
|---|---|---|
| `DATABASE_URL` | backend (required) | PostgreSQL connection string of the pool. On EKS with PgBouncer switched on it leads to the in-cluster PgBouncer in transaction mode (`...@pgbouncer.<namespace>.svc.cluster.local:6432/...?sslmode=disable&default_query_exec_mode=cache_describe`), so no state may outlive a transaction on it; see "Database connections" below |
| `DATABASE_LISTEN_URL` | backend (with `SYNC_FANOUT=postgres`), deployment | Always the direct RDS URL, also when PgBouncer is on; the backend falls back to `DATABASE_URL` when unset (fine without PgBouncer). For connections that need one server session: `LISTEN` (#184), a session-level advisory lock, `SET` without `LOCAL`, a temporary table. Written into the runtime Secret by `scripts/deploy-eks.sh` |
| `JWT_SECRET` | backend (required) | Session signing key, at least 32 bytes |
| `PORT` | backend | Listen port, default 8080 |
| `COOKIE_SECURE` | backend | `true` or `false`: the `Secure` flag of the cookies. With it the session cookie is `__Host-session`, so no sibling subdomain can set or shadow it; without it `session` (#294). Unset, `APP_ENV` decides. The chart sets `true` for every release (`cookieSecure`, dev included) |
| `APP_ENV` | backend | When `COOKIE_SECURE` is unset: `development` drops the cookie's `Secure` flag for plain-HTTP localhost; anything else keeps it |
| `TRUSTED_PROXIES` | backend | Comma-separated CIDRs of the reverse proxies in front. Only they may name the client in `X-Forwarded-For`, which the login and register limits use. Each IPv4 entry must be /8 or narrower and each IPv6 entry /16 or narrower, apart from the private `fc00::/7` and `fd00::/8`; wider entries are refused at startup. IPv4-mapped entries such as `::ffff:10.42.0.0/112` are read as `10.42.0.0/16` and must be /96 or narrower. Empty by default: the header is ignored |
| `STATIC_DIR` | backend | Folder of the built frontend to serve (the image sets it) |
| `MAX_DOCUMENTS_PER_USER`, `MAX_VERSIONS_PER_DOCUMENT`, `MAX_STORAGE_MB_PER_USER`, `MAX_MEMBERSHIPS_PER_USER` | backend | Storage and membership limits; default 100, 50, 200 and 1000 |
| `DB_MAX_CONNS`, `DB_MIN_CONNS`, `DB_MAX_CONN_LIFETIME`, `DB_MAX_CONN_IDLE_TIME` | backend | Database pool of each pod; default 10, 1, `30m` (with a tenth of it as jitter) and `5m`. Durations use Go syntax (`90s`, `1h`). An invalid value, a maximum below 1 or a minimum above the maximum stops the start. A variable that is set wins over the matching `pool_max_conns`, `pool_min_conns`, `pool_max_conn_lifetime` or `pool_max_conn_idle_time` parameter of `DATABASE_URL`; without the variable the URL parameter is kept, and without both the default applies. Helm: `db.*` in `values.yaml` |
| `SYNC_MAX_JOINS`, `SYNC_MAX_JOIN_MB`, `SYNC_MAX_QUEUED_MB`, `SYNC_CLOSE_WINDOW` | backend | Sync memory of each pod; default 32, 64, 8 and `5s`. See [Sync memory](#sync-memory). Ranges: joins 1-10000, join MB 1-4096, queued MB 2-1024, window `0s`-`20s`; a value outside stops the start. Helm: `sync.*` in `values.yaml` |
| `SYNC_FANOUT`, `SYNC_FANOUT_FLUSH` | backend | Cross-pod sync (#184). `off` (default): a room sees only its own pod's writes, as with one replica. `postgres`: each pod sends what its rooms committed, and its clients' cursors, to the other pods with `pg_notify` every `SYNC_FANOUT_FLUSH` (default `15ms`, `1ms`-`1s`), and listens on one direct connection (`DATABASE_LISTEN_URL`). See [Cross-pod sync](#cross-pod-sync). Helm: `sync.fanout` (off; #189 turns it on with the replicas) |
| `GOMEMLIMIT` | backend (Go runtime) | Soft heap limit; the chart sets `goMemLimit` (200MiB, about 80% of the 256Mi pod limit; 150MiB in dev) |
| `RATE_LIMIT_WINDOW`, `LOGIN_LIMIT_PER_USER_IP`, `LOGIN_LIMIT_PER_IP`, `LOGIN_LIMIT_PER_USER`, `REGISTER_LIMIT_PER_IP` | backend | Login and register limits per fixed window; default `15m`, 5 per (address, username), 30 per address, 10 per username (a known-device cookie skips this one) and 10 registrations per address. The counters are in the `rate_limits` table, so they hold for every pod together; if the database cannot be reached, login and register answer 503 without checking a password. Whole numbers from 1 to 1000000, a window from `1s` to `24h`; an invalid value stops the start. Helm: `rateLimits.*` in `values.yaml`; `values-loadtest.yaml` raises them for a load test and is refused for `collab-prod` |
| `RATE_LIMIT_WINDOW`, `LOGIN_LIMIT_PER_USER_IP`, `LOGIN_LIMIT_PER_IP`, `LOGIN_LIMIT_PER_USER`, `REGISTER_LIMIT_PER_IP` | backend | Login and register limits per fixed window; default `15m`, 5 per (address, username), 30 per address, 10 per username (a known-device cookie skips this one) and 10 registrations per address. The counters are in the `rate_limits` table, so they hold for every pod together; if the database cannot be reached, login and register answer 503 without checking a password. Whole numbers from 1 to 1000000, a window from `1s` to `24h`; an invalid value stops the start. Helm: `rateLimits.*` in `values.yaml`; `values-loadtest.yaml` raises them for a load test; in `collab-prod` the chart refuses any limit looser than production's, however set (#224) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`), `OTEL_EXPORTER_OTLP_HEADERS`, `TRACE_SAMPLE_RATIO` | backend | OpenTelemetry traces over OTLP/HTTP (#117): a server span per request (WebSocket: the handshake only) with a child span per database query, `trace_id` and `span_id` in the request's log lines. Off unless an endpoint is set. The base endpoint gets `/v1/traces` appended; headers are `name=value` pairs, values URL-encoded (`Authorization=Basic%20...`), a secret. `TRACE_SAMPLE_RATIO` 0-1, default 0.05 (recommended, with Traefik's tracing off until #358 is fixed: 1 in 20 requests traced); the app keeps a request by its own random draw, so a caller's trace ID or sampled flag cannot raise it (`sampled=false` is followed); an incoming `traceparent` is continued, its `tracestate` dropped (#352). Helm: `tracing.*` in `values.yaml`, from the Secret `otel-traces`; see `_docs/alerts.md` "Traces" |
| `GEMINI_API_KEY`, `GEMINI_MODEL` | backend | AI actions in the editor (summarize, improve; #264) through the Gemini API. Unset key: the actions are off and `POST /api/documents/{id}/ai` answers 503. `GEMINI_MODEL` defaults to `gemini-2.5-flash`. A secret: in production it goes in the runtime Secret (read through `envFrom`), locally in the git-ignored `.env`; never commit it |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_API_BASE_URL` | backend | Access-request notifications to document owners (#339) through the Telegram Bot API (`sendMessage`). Unset token: notifications are off (graceful no-op; `POST /api/documents/{id}/access-requests` still returns 202). `TELEGRAM_API_BASE_URL` defaults to `https://api.telegram.org`. `TELEGRAM_BOT_TOKEN` is a secret; never commit or log it |
| `API_PROXY_TARGET` | Vite dev and preview | Where `/api` (HTTP and WebSocket) and `/healthz` go; default `http://localhost:8080`, and `make dev` sets it from `PORT` |
| `PGTEST_PORT` | scripts, Makefile | Port of the local test cluster (default 54330) |
| `APP_PORT`, `POSTGRES_PASSWORD` | Docker Compose | Published port, and the database password created in `.env` by `make up` |

`GET /healthz` answers 200 while the database is reachable, else 503. In the image, `/app/server healthcheck` runs that check.

### Sync memory

When a pod drains, its clients reconnect to the other pods within about a second. Each join streams the document's stored state (snapshot up to 8 MiB plus the log) from the database a piece at a time (`backend/syncjoin.go`), so it never holds a whole document in memory. Four limits keep one pod's memory bounded (#182, #225, #226):

- **Joins in progress** (`SYNC_MAX_JOINS`, 32): a join holds a slot from reading the state until its `SYNC_DONE` is written to the socket. Further joins wait; the client sees a slower open, not an error. One user holds at most a quarter of the slots (8). A join that has held its slot for 10 s gives it up to a join that waits for one (of the pod, or of the same user) at its next yield point, and queues again behind it (#237). It yields between log frames and between the 64 KiB fragments of a snapshot or a larger row (#246), so a slow join delays the others by the 10 s lease plus the one write in progress then: up to about 10.5 s for a fragment, and up to about 12 s for a log frame that holds a whole 255 KiB piece, so about 20 s at most (8 s measured with 32 sockets of four accounts reading a 2 MiB snapshot at 8 KiB/s, where yielding only between 255 KiB pieces took 24 s). While no join waits, a join keeps its slot, so a slow client on an idle pod still opens its document (#238): locally a 2 MiB log at 34 KiB/s and a 2 MiB snapshot at 16 KiB/s both open, also when the document is compacted meanwhile (#247, below; the conditions are there). Only a single write that is too slow drops the client (10 s plus its size at 128 KiB/s per frame; snapshots and large rows are written in 64 KiB fragments; logged as `sync: join too slow`).
- **Opening state in memory** (`SYNC_MAX_JOIN_MB`, 64): every join reads its state in pieces of at most 255 KiB (log rows in batches; a larger row or snapshot as fragments of one WebSocket message) and takes a 512 KiB share of this budget per piece, the piece plus the driver's read buffer, returned once the piece is written. So a join holds 512 KiB whatever the document's size, a slow reader cannot hold more than its share, and with the defaults the joins in progress hold at most 32 x 512 KiB = 16 MiB; the budget is the ceiling when `SYNC_MAX_JOINS` is raised. Rows compacted between two of a join's messages are replaced by the snapshot that took their place. A snapshot or row larger than one piece is pinned while it streams (a `join_pins` row, expiring after 2 minutes unrenewed, deleted when the value is written), and a compaction that would remove a pinned value waits for it: the request stays outstanding and the next writer is asked 200 rows later. Before each piece the join checks its pin in the database and takes it again once 30 s have passed. This is bounded twice: once more than 1,000 rows (5 x 200) follow the snapshot, the compaction goes ahead, and a join still streaming the old value is dropped and starts over (#247); and a pin lapses when its join waits at the gate or for the budget longer than the rest of its lease (with many trickling accounts on one pod, see below), so a parked join defers compactions for at most 2 minutes. When such a join resumes, it takes its pin again before it reads on, if the value is still there; if a compaction removed it meanwhile, the join is dropped and starts over (#357). So a slow or stalled reader can delay a compaction by at most 800 rows, not keep the log growing. Snapshots and log rows are stored uncompressed out of line (`SET STORAGE EXTERNAL`, #257), so each piece is read without decompressing the value before it: locally an 8 MiB compressible snapshot read in 33 pieces took 16 ms of database time instead of 43 ms (12 ms read whole), and a drain wave of 32 such joins at once 0.29 s instead of 0.85 s (`BenchmarkJoinSnapshotPieces`). The disk holds these values uncompressed; storage limits count their length either way.
- **Live queue per client** (`SYNC_MAX_QUEUED_MB`, 8, eight of the largest live frames; was 64): a client with more unread live updates is dropped and resyncs on reconnect. Broadcast frames are shared by the room's clients, so this is a per-client ceiling, not a per-client cost. While a client joins, its live frames wait behind its opening state and count against this cap.
- **Close window** (`SYNC_CLOSE_WINDOW`, `5s`): on shutdown the joined sockets close with 1001 in random batches (at least 10 sockets, at most 50 batches) spread over the window with jitter, so the other pods see a ramp instead of one wave. The server waits for the last batch, the window plus 5 s at most (at least 10 s), which must stay below the pod's `terminationGracePeriodSeconds` (30 s); hence the 20 s maximum. `0s` closes everything at once.

What is still not bounded by these limits: the read buffers that pgx keeps in its pool after a read (256 KiB each at most for the join's reads, freed by the GC), and the queue itself: a user's joins, admitted or waiting, are at most 8, so with k accounts trickling 8 sockets each a new join waits behind up to 8k of them, about k/4 rounds, each the lease plus the one frame or fragment being written, about 10 s and at most about 20 s per round (8 s measured for four accounts reading a 2 MiB snapshot at 8 KiB/s), where it used to be the attacker's whole join, about 9 minutes for a 64 MiB document; no limit per address applies to sockets (#183 limits login and register only).

Sizing, per pod (estimates until #175 measures them): a baseline for the runtime, the database pool and buffers; up to 16 MiB of opening state with the defaults (at most `SYNC_MAX_JOIN_MB`); about 50 KB per idle socket (#176); at most 4 KiB per socket waiting at the gate, its latest AWARENESS, which the room gets once the join is admitted, so presence is not lost in a reconnect wave (#255); and the live queues of slow clients. Measured in the tests, with the GC at 10%: `TestSyncJoinWaveMemoryBounded` (200 sockets at once to 1 MiB documents, slow readers) grows the heap by about 11-18 MiB, against 40-60 MiB when every join was loaded whole and more than 220 MiB without limits; `TestSyncLargeJoinMemoryBounded` grows it by under 1 MiB for one join of a 100 MiB log (was 106 MiB) and by about 11 MiB for 32 joins of 8 MiB snapshots (was 159 MiB). Both tests fail above 32 MiB, twice the 16 MiB ceiling; `TestSyncJoinWaveMemoryBounded` also checks that a regression to about 70 MiB (each join in progress holding 1.5 MiB more) fails (#258). The defaults fit today's 256Mi limit with `GOMEMLIMIT` at 200MiB. For about 1,700 sockets per pod (the 100K tier, #189) plan on 384Mi requested and a 768Mi limit, `goMemLimit` about 600MiB, and `SYNC_MAX_JOIN_MB` up to 128.

### Cross-pod sync

With `SYNC_FANOUT=postgres` (#184, [ADR 0001](_docs/decisions/0001-capacity-100k.md)) any pod may hold a room for any document; no sticky routing.

- After a write commits, the room hands `{doc, seq, update}` to its pod's publisher. Every 15 ms the publisher sends what is pending as `pg_notify('collab_sync', ...)` calls in one transaction of its own with `synchronous_commit = off`, never inside a write transaction (a committing NOTIFY takes a database-wide lock). A payload stays under 8,000 bytes; an update over 2 KiB travels as a reference `{doc, seq}`. Cursors go the same way, the last one per client and flush.
- One listener connection per pod (`application_name` `collab-sync-listen`, `DATABASE_LISTEN_URL`) hands what it hears to a bounded inbox (1,024 notifications, at most 8 MiB, as it holds only the payloads). A dispatcher decodes each one and appends each item to its room's own queue without waiting for the room (256 items per room, 8 MiB for all rooms of a pod), so a room that is busy on the database delays only its own document (#354); a room whose queue overflows drops it and catches up from the database instead. A queued item keeps only its kind, seq and its own copy of the update or cursor bytes, never the notification it came from, and the 8 MiB counts what the items hold: their bytes as allocated plus every slot of the rooms' queues; a room that closes subtracts what is still queued (#361). Measured (`TestFanoutQueuedMemoryIsBounded`): 1,000 busy rooms fed full notifications of cursors grow the live heap by 7.9 MiB with 8.0 MiB counted, where items that kept their notifications grew it by about 106-119 MiB; a full inbox holds its 7.7 MiB of payloads and nothing more (`TestFanoutInboxMemoryIsBounded`). A room broadcasts `seq == room seq + 1` and ignores older ones; on a gap or a reference it reads the missing rows from `doc_updates` by `seq` and broadcasts them in order. A local write that finds rows it has not broadcast sends them first, then acks. Only a catch-up that cannot succeed (rows compacted meanwhile, more than 4,096 rows behind, document gone) still closes the room's sockets with 1001.
- Notifications are hints. A lost one is healed by the next one's gap; after a listener reconnect or an inbox overflow every room catches up from the database; a failed `pg_notify` is retried as references. The listener pings its connection after 30 s of silence. Every 5 s each pod also compares its rooms with `documents.last_seq` (one query per pod) and catches up any room that is behind, so a lost notification reaches the clients within 5 s even if nothing else happens to the document.
- Shutdown: after the hub has closed its last socket, the publisher sends what its rooms committed since the last flush (at most 2 s, within the shutdown timeout) before the pool closes (#355). A pod that crashes cannot: rows it acked in its last 15 ms reach the other pods' clients by that 5 s check, or earlier by the next write, a join, or the writer's reconnect.
- Any session of the database can `NOTIFY` on the channel (PostgreSQL has no permission on channels). A pod therefore accepts only payloads of version 2 signed with HMAC-SHA256 under a key derived from `JWT_SECRET`, sent less than a minute ago; anything else is ignored and counted (`fanout_rejected`) and the rows are healed by seq (#356). Pods with different `JWT_SECRET`s (a rotation in the middle of a rollout), or whose clocks differ by more than a minute, ignore each other's notifications until they agree again: updates still arrive through the 5 s check, but cursors and presence do not cross between those pods meanwhile (users on the other pods are not shown, and a cursor there is not seen here). The rejection is logged at most once a minute and counted in `fanout_rejected`. A signed payload replayed by a session with database access within its minute brings no update twice (a room ignores a seq it has already sent), but a replayed cursor frame is broadcast again, so a client that joined meanwhile can briefly show a stale cursor of a user who has left, until the awareness timeout (30 s) removes it.
- `sync_stats` adds `fanout_published`, `fanout_notifies`, `fanout_flush_errors`, `fanout_flush_max`, `fanout_received`, `fanout_dropped`, `fanout_rejected`, `fanout_reconnects`, `fanout_listening`, `fanout_queue_usage` (`pg_notification_queue_usage()`, read every 5 s; a warning is logged above 0.5), `remote_rows`, `catch_ups`, `remote_overflows`, `remote_queued_bytes` and `role_checks` (#185). Switch to Redis behind the same interface if `pg_stat_activity` shows waits on the notify lock, publish latency p95 exceeds 50 ms (measured locally: 15.3 ms publish to delivery, `BenchmarkFanoutPublishLatency`; 15.2 ms client to client across pods, `TestFanoutClientLatency`; both dominated by the 15 ms flush) or `fanout_queue_usage` keeps growing (alert above 0.5).
- The NOTIFY queue (8 GB by default) is one per PostgreSQL server, shared by every database on it, and it is only freed once every listening session of the server has read past a notification. Prod and dev share one RDS instance, so a stuck listener in dev (a session that has run `LISTEN` and then sits in a long transaction) fills prod's queue too; once it is full, `pg_notify` fails, the publisher retries as references and the pods heal only by the 5 s check. `fanout_queue_usage` shows the same value in both environments; look in `pg_stat_activity` of either database for a long-open transaction (`xact_start`) and end it.
- Access changes cross pods too (#185). After a member is removed or changes role, the link access changes, ownership is transferred or the document is deleted, the pod that served the REST call closes its own affected sockets and announces the change in its next flush; every other pod closes its affected sockets with the same rule (4403, deletion 4404), within milliseconds (2-16 ms measured across two test servers with a 5 ms flush, `TestFanoutAccessChangeClosesOnEveryPod`; add the 15 ms flush in production). After a listener reconnect or an overflow, or when a failed flush resends a change, each room re-reads the role of each open socket in one query and closes those that changed (`role_checks` in `sync_stats`). The announcement is a hint: every write re-reads its writer's role in its own statement (#180), so a write after revocation is refused with 4403 and not stored even if it is lost. What a lost announcement can still let through: a reader on another pod keeps receiving the updates committed meanwhile until it reconnects or writes; this happens only if the announcing pod crashes inside its flush interval. Production still runs one replica until #189.

### Database connections

In production the app's pool can go through an in-cluster PgBouncer (`deploy/helm/pgbouncer`, #186), which keeps the number of RDS connections fixed (prod 40, dev 10) however many pods run. It is **off by default**; `_docs/deploy.md` ("PgBouncer") says how to switch it on and back. PgBouncer runs in **transaction mode**: a server connection belongs to a client only for one transaction. Hence:

- Through `DATABASE_URL` (the pool), keep every piece of state inside one transaction: `pg_advisory_xact_lock` / `pg_try_advisory_xact_lock` (the schema lock is transaction-scoped; the job queue's `FOR UPDATE SKIP LOCKED` row locks last one statement), `SET LOCAL`, `NOTIFY` (delivered at commit).
- Anything that needs one session for longer uses `DATABASE_LISTEN_URL`, straight to RDS: the `LISTEN` connection of cross-pod sync (#184, one per pod), a session-level `pg_advisory_lock`, a plain `SET`, a temporary table, a `search_path` given at connect. Count one such connection per pod against RDS `max_connections`.
- CI enforces the first point: the Semgrep rule `go-session-state-through-pool` (`.github/quality/semgrep-rules/`, #231) fails a pull request that adds a plain `SET`, `set_config(..., false)`, `pg_advisory_lock` / `pg_try_advisory_lock`, `LISTEN`, `PREPARE` or a temporary table to backend code. A line that really runs on a `DATABASE_LISTEN_URL` connection says so with `// nosemgrep: go-session-state-through-pool`.
- pgx uses unnamed statements on the pooled URL (`default_query_exec_mode=cache_describe`): PgBouncer 1.26.1 drops a client that sends again a named statement whose first Parse failed, which pgx's statement cache does.

### Background jobs

Work that should not run in an HTTP request goes through a job queue in PostgreSQL (#193, `backend/jobs.go`, table `jobs`). This is the project's async queue for `final-project-requirements.md` §3.6: no new service, no new dependency, $0 (option A of #193; SQS and Redis were the alternatives).

- **Enqueue:** `enqueueJob(ctx, db, kind, payload, opts)` adds a row; `db` may be the request's own transaction, so the job exists only if the request's write commits. A `UniqueKey` makes a repeated enqueue a no-op.
- **Workers:** every pod runs 2 workers (`jobWorkers`). An idle pod looks for a job every 5 s with one statement that selects a ready row `FOR UPDATE SKIP LOCKED` and marks it running, so two workers on any pods never take the same job and never wait for each other. A pod takes only the kinds it has a handler for, so two versions can share the table during a rollout.
- **Lease:** a taken job is leased for its handler's timeout plus 30 s (`locked_until`). If the pod dies, the lease runs out and another worker takes the job as its next attempt. A worker whose lease ran out cannot overwrite the newer attempt's result.
- **Retries:** a failed or panicking run is retried after 10 s, doubling up to 30 minutes; after `max_attempts` (default 5) the job is `dead`, logged at error level as `job dead` with its kind, id and last error, and kept 30 days (finished jobs 7 days). Delivery is at least once, so handlers are idempotent.
- **Shutdown:** on SIGTERM a pod takes no new job, gives running jobs 5 s to finish, and hands the rest back to the queue without using up an attempt.
- **Jobs today:** `purge_trash`, hourly: each pod enqueues the job of the current hour of the database clock at start and every 5 minutes (key `purge_trash@<hour>`), only the first enqueue of the hour creates it, and one worker runs it. It deletes documents trashed over 30 days ago, expired `rate_limits` rows (#183) and old finished jobs.

Look at the queue with `SELECT kind, state, count(*) FROM jobs GROUP BY 1, 2;` and at failures with `SELECT id, kind, attempts, last_error FROM jobs WHERE state = 'dead';`. A dead job can be run again with `UPDATE jobs SET state = 'queued', attempts = 0, run_at = now(), finished_at = NULL WHERE id = ...;`.

## Architecture

System context, from [`docs/specs/ARCHITECTURE.md`](docs/specs/ARCHITECTURE.md) §1:

```mermaid
flowchart LR
  user([Browser: React + TipTap + Yjs<br/>IndexedDB offline copy])
  subgraph AWS["AWS ap-southeast-2"]
    alb[ALB]
    subgraph EKS["EKS cluster"]
      traefik[Traefik ingress<br/>edge rate limit]
      app[Go server<br/>REST + sync WebSocket + SPA]
      pgb[(PgBouncer<br/>optional, #186)]
    end
    rds[(RDS PostgreSQL)]
    sm[Secrets Manager]
    cw[CloudWatch alarms]
    lambda[Lambda on-call responder]
  end
  gemini[Gemini API]
  tg[Telegram]
  graf[Grafana Cloud<br/>logs + metrics]

  user -- HTTPS/HTTP + WSS/WS --> alb --> traefik --> app
  app --> pgb --> rds
  app -. direct when PgBouncer is off .-> rds
  app -- AI actions --> gemini
  sm -. runtime Secret at deploy .-> app
  alb -- metrics --> cw -- SNS --> lambda --> tg
  app -- logs via Alloy --> graf
  lambda -- reads logs --> graf
```

Request and sync flow inside the app:

```mermaid
flowchart LR
    B["Browser · React and TipTap"] <-->|Yjs| I[(IndexedDB)]
    B -->|HTTPS and WSS| E["ALB and Traefik"]
    E -->|REST| A["Go API"]
    E <-->|WebSocket| R["Document rooms"]
    A --> D[(PostgreSQL)]
    R <-->|Snapshots and updates| D
    W["Job workers"] <-->|Job queue| D
    D -.->|Optional LISTEN/NOTIFY| R
```

REST handlers and rooms share the Go process. Cross-pod fan-out defaults to off. See [Cross-pod sync](#cross-pod-sync) for its limits.

The **sync protocol** uses binary WebSocket frames whose first byte is the type; integers are big-endian, and the server never decodes Yjs data.

1. On join, the server sends `STATE` frames (the snapshot first, then the log rows), then `SYNC_DONE`.
2. The client then sends, as one `UPDATE`, whatever it has that the server lacks; this is how offline edits get in.
3. Each `UPDATE` is committed, `ACK`ed to its sender with its seq, and broadcast to the others. `AWARENESS` (cursors) is relayed and never stored.
4. When more than 200 rows follow the snapshot, the writer is sent `COMPACT_REQUEST`. It answers with `COMPACT` (the full state), and the server replaces the snapshot and drops those rows.

Close codes:
- **4403:** a viewer wrote, or the person's role changed or was removed. The client refetches its role.
- **4404:** the document was deleted.
- **1009:** a frame was too large.
- **1002:** a frame was malformed.

The full protocol and the REST API are in [`_docs/plan.md`](_docs/plan.md) and [`_docs/openapi.yaml`](_docs/openapi.yaml).

## Project layout

```
backend/           Go API and sync server (main.go, auth, documents, members, versions, sync, static files)
backend/db/        schema.sql, idempotent, applied at every start
frontend/src/
  services/        every REST call (api.ts, http.ts) and user-facing error messages
  collab/          sync protocol, Yjs provider, local (IndexedDB) store, comments and versions data
  editor/          TipTap editor, carets and margin, side panels, share dialog
  pages/           log in and register, dashboard, editor page
  test/            fakes for tests: in-memory API, sync server, WebSocket, local store
scripts/           test database, dev runner, compose .env, script tests
Dockerfile         one image: Go server plus the built frontend (distroless, non-root)
docker-compose.yml the image plus PostgreSQL for local use
_docs/             plan, API spec, design, backlog, process, questions
```

## Design decisions

- **The server never decodes Yjs.** It stores and relays opaque updates in one order per document. This keeps the server small, but see the limits below.
- **The client works out what to send after `SYNC_DONE`** from the server's own rows. That covers offline edits, delete-only edits and updates whose ACK was lost.
- **Compaction is answered only once the client has every row up to the requested seq**, so a snapshot can never drop rows.
- **Remote awareness and comment data are validated before display.** Inks are derived from the user id, never taken from another client, and your own entry cannot be overwritten.
- **Newer content is never deleted.** The editor runs with TipTap's content check. If a document holds content this build cannot show (written by a newer app), the tab stops syncing and asks for a reload instead of deleting that content for everyone.
- **A non-member gets 404, never 403**, so documents cannot be discovered.
- **Visual design** follows [`_docs/DESIGN.md`](_docs/DESIGN.md): many inks on one page, and the margin signature.

## Known limits

- **Editors are trusted.** See Q3–Q5 in [the project questions](_docs/questions.md). An editor can change the name or colour shown on a cursor, change who appears to have written a comment, or send invalid changes that make the document unusable. The client never lets remote data overwrite your own cursor entry. Viewers cannot write. Give edit access only to people you trust and use version history to restore an earlier copy if needed.
- **Single instance.** Rooms live in one server's memory. Cross-pod sync of updates and cursors exists behind `SYNC_FANOUT=postgres` (#184), and socket closes after access changes cross pods too (#185); production keeps one instance until #189 turns fan-out on with the replicas. The login and register limits and the hourly trash purge already work across instances (PostgreSQL).
- **Deploy all clients together.** A client older than the document's content stops instead of syncing (see above), and must reload. Tabs left open across a deploy, and the PWA cache, are where this shows up.
- **Offline has edges.**
  - Log out deletes the local copies. If one holds edits the server does not have, it asks first. Offline, the server session stays open.
  - Right after an offline reload the status says "not saved yet" until the server has confirmed the local copy.
  - When a session expires with unsent edits, the page keeps them and asks you to log in again in place.
- **Rate limits are per client address**, IPv6 grouped by /64. Behind a reverse proxy, set `TRUSTED_PROXIES`; without it every client shares the proxy's address.
- **Hosting.** The image and Compose file run the app anywhere Docker runs. The public deployment target is AWS (`ap-southeast-2`); the detailed architecture is pending approval (Q1, `_docs/rules.md`, #11).

## Documents

- [`_docs/guide/`](_docs/guide/README.md): plain-language guide: how it works, load testing, where every metric is, glossary
- [`_docs/plan.md`](_docs/plan.md): features, tables, rules, REST API and sync protocol
- [`_docs/openapi.yaml`](_docs/openapi.yaml): the REST API in OpenAPI form
- [`_docs/DESIGN.md`](_docs/DESIGN.md): the visual design
- [`_docs/tasks.md`](_docs/tasks.md): the backlog, one task per GitHub issue
- [`_docs/testing-guidelines.md`](_docs/testing-guidelines.md): how tests are written
- [`_docs/process.md`](_docs/process.md): roles and the task lifecycle
- [`_docs/questions.md`](_docs/questions.md): open questions and team decisions
