# collab-editor

A real-time collaborative document editor. People sign up, create documents, share them with editors and viewers, and write together with live cursors, each person in their own ink. Edits made offline merge when the connection comes back. Documents keep named versions and comment threads.

Live: https://collabeditor.com

- API: https://api.collabeditor.com (the same production app)
- Dev: https://dev.collabeditor.com (the `collab-dev` release, its own database)
- Observability: https://obs.collabeditor.com (redirects to the CloudWatch RED dashboard; AWS console login)

The three subdomains answer once the #289 Terraform change is applied and deployed (`_docs/deploy.md`, "Hostnames").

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
| `DATABASE_LISTEN_URL` | deployment (not read by the backend yet) | Always the direct RDS URL, also when PgBouncer is on. For connections that need one server session: `LISTEN` (#184), a session-level advisory lock, `SET` without `LOCAL`, a temporary table. Written into the runtime Secret by `scripts/deploy-eks.sh` |
| `JWT_SECRET` | backend (required) | Session signing key, at least 32 bytes |
| `PORT` | backend | Listen port, default 8080 |
| `COOKIE_SECURE` | backend | `true` or `false`: the `Secure` flag of the cookies. With it the session cookie is `__Host-session`, so no sibling subdomain can set or shadow it; without it `session` (#294). Unset, `APP_ENV` decides. The chart sets `true` for every release (`cookieSecure`, dev included) |
| `APP_ENV` | backend | When `COOKIE_SECURE` is unset: `development` drops the cookie's `Secure` flag for plain-HTTP localhost; anything else keeps it |
| `TRUSTED_PROXIES` | backend | Comma-separated CIDRs of the reverse proxies in front. Only they may name the client in `X-Forwarded-For`, which the login and register limits use. Each IPv4 entry must be /8 or narrower and each IPv6 entry /16 or narrower, apart from the private `fc00::/7` and `fd00::/8`; wider entries are refused at startup. IPv4-mapped entries such as `::ffff:10.42.0.0/112` are read as `10.42.0.0/16` and must be /96 or narrower. Empty by default: the header is ignored |
| `STATIC_DIR` | backend | Folder of the built frontend to serve (the image sets it) |
| `MAX_DOCUMENTS_PER_USER`, `MAX_VERSIONS_PER_DOCUMENT`, `MAX_STORAGE_MB_PER_USER`, `MAX_MEMBERSHIPS_PER_USER` | backend | Storage and membership limits; default 100, 50, 200 and 1000 |
| `DB_MAX_CONNS`, `DB_MIN_CONNS`, `DB_MAX_CONN_LIFETIME`, `DB_MAX_CONN_IDLE_TIME` | backend | Database pool of each pod; default 10, 1, `30m` (with a tenth of it as jitter) and `5m`. Durations use Go syntax (`90s`, `1h`). An invalid value, a maximum below 1 or a minimum above the maximum stops the start. A variable that is set wins over the matching `pool_max_conns`, `pool_min_conns`, `pool_max_conn_lifetime` or `pool_max_conn_idle_time` parameter of `DATABASE_URL`; without the variable the URL parameter is kept, and without both the default applies. Helm: `db.*` in `values.yaml` |
| `RATE_LIMIT_WINDOW`, `LOGIN_LIMIT_PER_USER_IP`, `LOGIN_LIMIT_PER_IP`, `LOGIN_LIMIT_PER_USER`, `REGISTER_LIMIT_PER_IP` | backend | Login and register limits per fixed window; default `15m`, 5 per (address, username), 30 per address, 10 per username (a known-device cookie skips this one) and 10 registrations per address. The counters are in the `rate_limits` table, so they hold for every pod together; if the database cannot be reached, login and register answer 503 without checking a password. Whole numbers from 1 to 1000000, a window from `1s` to `24h`; an invalid value stops the start. Helm: `rateLimits.*` in `values.yaml`; `values-loadtest.yaml` raises them for a load test; in `collab-prod` the chart refuses any limit looser than production's, however set (#224) |
| `GEMINI_API_KEY`, `GEMINI_MODEL` | backend | AI actions in the editor (summarize, improve; #264) through the Gemini API. Unset key: the actions are off and `POST /api/documents/{id}/ai` answers 503. `GEMINI_MODEL` defaults to `gemini-2.5-flash`. A secret: in production it goes in the runtime Secret (read through `envFrom`), locally in the git-ignored `.env`; never commit it |
| `API_PROXY_TARGET` | Vite dev and preview | Where `/api` (HTTP and WebSocket) and `/healthz` go; default `http://localhost:8080`, and `make dev` sets it from `PORT` |
| `PGTEST_PORT` | scripts, Makefile | Port of the local test cluster (default 54330) |
| `APP_PORT`, `POSTGRES_PASSWORD` | Docker Compose | Published port, and the database password created in `.env` by `make up` |

`GET /healthz` answers 200 while the database is reachable, else 503. In the image, `/app/server healthcheck` runs that check.

### Database connections

In production the app's pool can go through an in-cluster PgBouncer (`deploy/helm/pgbouncer`, #186), which keeps the number of RDS connections fixed (prod 40, dev 10) however many pods run. It is **off by default**; `_docs/deploy.md` ("PgBouncer") says how to switch it on and back. PgBouncer runs in **transaction mode**: a server connection belongs to a client only for one transaction. Hence:

- Through `DATABASE_URL` (the pool), keep every piece of state inside one transaction: `pg_advisory_xact_lock` / `pg_try_advisory_xact_lock` (the schema lock and the trash-purge lock are both transaction-scoped), `SET LOCAL`, `NOTIFY` (delivered at commit).
- Anything that needs one session for longer uses `DATABASE_LISTEN_URL`, straight to RDS: the `LISTEN` connection of cross-pod sync (#184, one per pod), a session-level `pg_advisory_lock`, a plain `SET`, a temporary table, a `search_path` given at connect. Count one such connection per pod against RDS `max_connections`.
- CI enforces the first point: the Semgrep rule `go-session-state-through-pool` (`.github/quality/semgrep-rules/`, #231) fails a pull request that adds a plain `SET`, `set_config(..., false)`, `pg_advisory_lock` / `pg_try_advisory_lock`, `LISTEN`, `PREPARE` or a temporary table to backend code. A line that really runs on a `DATABASE_LISTEN_URL` connection says so with `// nosemgrep: go-session-state-through-pool`.
- pgx uses unnamed statements on the pooled URL (`default_query_exec_mode=cache_describe`): PgBouncer 1.26.1 drops a client that sends again a named statement whose first Parse failed, which pgx's statement cache does.

## Architecture

```
browser                                   Go server                         PostgreSQL
───────                                   ─────────                         ──────────
React pages ── REST (src/services) ──────▶ /api/... handlers ──────────────▶ users, documents,
                                                                             doc_members, doc_versions
TipTap ⇄ Y.Doc ⇄ CollabProvider ══ WS ═══▶ /api/documents/{id}/ws
              ⇅                            one room per document:          doc_updates (log),
          IndexedDB                        joins and updates in one order   documents.snapshot
          (offline copy)
```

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
- **Single instance.** Rooms and socket closes live in one server's memory; more than one instance is out of scope until cross-pod sync exists. The login and register limits and the hourly trash purge already work across instances (PostgreSQL).
- **Deploy all clients together.** A client older than the document's content stops instead of syncing (see above), and must reload. Tabs left open across a deploy, and the PWA cache, are where this shows up.
- **Offline has edges.**
  - Log out deletes the local copies. If one holds edits the server does not have, it asks first. Offline, the server session stays open.
  - Right after an offline reload the status says "not saved yet" until the server has confirmed the local copy.
  - When a session expires with unsent edits, the page keeps them and asks you to log in again in place.
- **Rate limits are per client address**, IPv6 grouped by /64. Behind a reverse proxy, set `TRUSTED_PROXIES`; without it every client shares the proxy's address.
- **Hosting.** The image and Compose file run the app anywhere Docker runs. The public deployment target is AWS (`ap-southeast-2`); the detailed architecture is pending approval (Q1, `_docs/rules.md`, #11).

## Documents

- [`_docs/plan.md`](_docs/plan.md): features, tables, rules, REST API and sync protocol
- [`_docs/openapi.yaml`](_docs/openapi.yaml): the REST API in OpenAPI form
- [`_docs/DESIGN.md`](_docs/DESIGN.md): the visual design
- [`_docs/tasks.md`](_docs/tasks.md): the backlog, one task per GitHub issue
- [`_docs/testing-guidelines.md`](_docs/testing-guidelines.md): how tests are written
- [`_docs/process.md`](_docs/process.md): roles and the task lifecycle
- [`_docs/questions.md`](_docs/questions.md): open questions and team decisions
