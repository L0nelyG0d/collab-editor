# Architecture map

Where things are and where to make a change. Behaviour and contracts are in `plan.md`, the flow through the layers in `e2e.md`, known defects in `problems.md`. Update this file in the same branch when a module is added, moved or changes its responsibility.

One Go process serves the REST API, the sync WebSocket and the built React app, with PostgreSQL behind it. Production is one image on EKS with **one replica**: sync rooms live in process memory (cross-pod fan-out over LISTEN/NOTIFY exists behind `SYNC_FANOUT=postgres`, #184; socket closes after access changes cross pods through it too, #185); the login and register limits are shared in PostgreSQL (`rate_limits`, #183).

## Backend (`backend/`, one Go package `main`)

| File | Responsibility | Depends on |
|---|---|---|
| `main.go` | Environment config, start, background jobs (`startJobs` in `jobs.go`), graceful shutdown (HTTP, sockets, then running jobs), `healthcheck` and `migrate` subcommands; `migrate_error.go`: the migrate failure log without host, user, database or server message (#299) | `server.go`, `store.go` |
| `jobs.go` | Background job queue in PostgreSQL (#193, table `jobs`): `enqueueJob` (also inside a request's transaction), `enqueuePeriodic` (one job per period of the database clock), workers per pod taking jobs with `FOR UPDATE SKIP LOCKED`, lease and retake after a dead pod, retries with backoff, `dead` after `max_attempts`, graceful stop. The hourly purge (`purgeJobHandler` / `purgeExpired` in `documents.go`) is its first job | `documents.go`, `main.go` |
| `server.go` | `Server`, **all routes** (`Handler`), CSRF guard (`guardWrites`, `sameOrigin`), JSON helpers, `/healthz` | every handler file |
| `logging.go`, `tracing.go` | JSON logs: one completion record per request or WebSocket session with `request_id`, `trace_id`, `user_id`, panic recovery (`logRequests`). Traces (#117, off without an OTLP endpoint): the server span in `logRequests` (WebSocket: ended at the upgrade), `span_id` in the log, the pgx query tracer (`dbTracer`, only inside a sampled request), the sampler (`requestSampler`: own random draw per request, follows only `sampled=false`, drops `tracestate`, #352), bounded OTLP/HTTP batch export, export errors summarized without their text | `server.go`, `main.go` (`setupTracing`) |
| `auth.go` | Register, log in, log out, JWT cookie (`__Host-session` when `COOKIE_SECURE`, else `session`, #294), `requireAuth` | `ratelimit.go`, `store.go` |
| `ratelimit.go` | Login and register limits in the `rate_limits` table (database-clock windows, bounded key buckets, atomic admission and 503 when the database is down), limit variables, `clientIP`, known-device cookie | `db/schema.sql` |
| `documents.go` | Document CRUD, trash, duplicate; **role rules**: `roleSQL`, `effectiveRole`, `loadDocument` | `sync.go` (closes sockets) |
| `doclist.go` | `GET /api/documents`: paged list (keyset, signed `cursor`, `limit`), `UNION ALL` of owned documents and memberships so both indexes are used; memberships are looked up by primary key so the plan never scans `documents` (#179, #207) | `documents.go` (`docColumns`, `roleSQL`, `likeEscaper`); `limits.go` bounds memberships per user |
| `ai.go` | Document AI actions through Gemini with timeouts, retry policy, and a circuit breaker (#264) | `documents.go`, `ratelimit.go` |
| `telegram.go` | Outbound Telegram Bot API (`sendMessage`) notifications for new access requests with timeouts, retries, circuit breaker, and token redaction (#339) | `ai.go` (`breaker`, `sleepContext`), `access.go` |
| `members.go`, `access.go` | Members; link access, access requests, ownership transfer | `documents.go`, `sync.go` |
| `versions.go` | Named versions (opaque Yjs states): list, save, preview, delete | `documents.go` |
| `input.go` | Request text checks before SQL (#214): `validText` (UTF-8, no NUL), `validTitle` (titles, version names: 400), `validUsername` (`usernameRE`; other names answer as unknown users) | `auth.go` (`usernameRE`) |
| `sync.go` | Sync protocol: `hub` -> `room` (one goroutine per document) -> `syncConn`; compaction; a live write is one statement (`storeUpdateSQL`: owner lock, role re-check, O(1) storage check) | `documents.go` (`roleSQL`), `limits.go`, `synclimits.go`, `fanout.go` |
| `synclimits.go` | Sync memory per pod: join gate (slots, a quarter per user, and the opening-state budget), live queue cap, staggered close at shutdown; `SYNC_*` variables | `sync.go` |
| `syncjoin.go` | A join's opening state, streamed by the connection's writer in 255 KiB pieces (one 512 KiB share of the budget each); yields its slot to a waiting join after a 10 s lease; follows compaction during the join | `sync.go`, `synclimits.go` |
| `fanout.go` | Cross-pod sync (#184): `fanout` interface and its PostgreSQL implementation (publisher batching `pg_notify` in its own transaction, one `LISTEN` connection per pod on `DATABASE_LISTEN_URL` with reconnect, bounded inbox, dispatcher into bounded per-room queues, HMAC-signed payloads, last flush on shutdown, a 5 s `last_seq` check and `pg_notification_queue_usage()` sampling); room catch-up from `doc_updates` by seq; access changes across pods and the room's role recheck after a possible loss (#185); `SYNC_FANOUT*` variables | `sync.go`, `sync_stats.go` |
| `limits.go`, `db/schema.sql` | Storage limits; per-owner counters `user_usage` kept by triggers (lock order: users, documents, user_usage) | - |
| `static.go` | Built frontend, SPA fallback, cache and security headers | `STATIC_DIR` |
| `store.go`, `db/schema.sql` | Schema applied under an advisory lock when `schema_version` records an older version or another hash (start or `server migrate`, #178, #204), user queries | - |

Tests sit beside the code and use a real PostgreSQL. Helpers: `helpers_test.go`, `testdb_test.go`, the WebSocket client in `sync_test.go`. List a new database test in `known-skips.txt`.

## Frontend (`frontend/src/`)

| Path | Responsibility | Depends on |
|---|---|---|
| `App.tsx` | Routes: `/login`, `/register`, `/`, `/trash`, `/d/:id` (editor loaded lazily) | `auth/`, `pages/` |
| `services/` | `api.ts` is **every REST call**, `http.ts` fetch and `ApiError`, `messages.ts` error texts, `ServicesContext.tsx` injection of API, socket and local store | - |
| `auth/AuthContext.tsx` | Session state, expiry, log out and clearing of local data | `services/`, `lib/offlineProfile.ts` |
| `collab/protocol.ts` | Frame encoding; mirrors `backend/sync.go` | - |
| `collab/provider.ts` | `CollabProvider`: connection, retry, offline diff, acks, compaction, awareness | `protocol.ts`, Yjs |
| `collab/useCollab.ts` | Y.Doc, provider and local copy for one open document; list of peers | `provider.ts`, `localStore.ts` |
| `collab/indexedDbStore.ts`, `lazyStore.ts` | Offline copy per user and document | y-indexeddb |
| `collab/comments.ts`, `versions.ts` | Comment threads in the Y.Doc; saving and restoring a version | Yjs |
| `editor/extensions.ts` | **Document schema** (TipTap). A change affects stored documents and older clients | `formatting.ts`, `commentMark.ts` |
| `editor/` (rest) | Editor, toolbar, carets, margin, side panels, share dialog, export | `collab/`, `services/` |
| `pages/` | Screens. `EditorPage.tsx` joins REST, sync, access changes and panels | all of the above |
| `test/` | Fakes: API, sync server, timers, local store | - |

## Delivery

| Path | Responsibility | Depends on |
|---|---|---|
| `Dockerfile` | Vite build + Go binary -> one distroless, non-root image | `frontend/`, `backend/` |
| `Makefile`, `scripts/` | Local commands, test database; `deploy-eks.sh` deploys one image to one namespace | Local PostgreSQL 16; for the deploy script the Helm chart, ECR, EKS and Secrets Manager |
| `.github/workflows/ci.yml` | Checks on every pull request and push to `main` | `backend/`, `frontend/`, `openapi.yaml`, `Dockerfile` |
| `.github/workflows/deploy.yml` | After a green CI on `main`: build, scan, ECR, dev, approval, prod | `ci.yml`, `Dockerfile`, `scripts/deploy-eks.sh`, the OIDC role from `infra/` |
| `deploy/helm/collab-editor/` | App chart; `values-dev.yaml`, `values-prod.yaml`, `values-loadtest.yaml` and `values-loadtest-edge.yaml` (raised login/register and edge limits for a load test, refused for collab-prod). `templates/ingress.yaml`: Ingress per host, rate limit, HSTS and compress (#341) middlewares, the host-less `/healthz` rule in prod; `templates/obs-redirect.yaml`: the `obs.` redirect; `templates/migrate-job.yaml`: the pre-install/pre-upgrade hook Job that runs `server migrate` on direct RDS before any pod is replaced (#295, `migrate.enabled`); `_helpers.tpl`: `collab.checkHost` (which hosts a namespace may serve, #250), `collab.route.check` and `collab.route.checkHost` (`dev.`/`loadtest*.` hosts outside prod, load tests on `loadtest*.` only, #242; also `obs.host`), `collab.rateLimits.check` (in `collab-prod` no login or register limit looser than production's, #224) and the prod edge-limit ceiling (#187). Checked by `scripts/test-chart.sh` and `scripts/helm-render-test.sh`; `scripts/test-deploy-eks.sh` checks `deploy-eks.sh` with stub cloud tools | The image in ECR, the runtime Secret written by `deploy-eks.sh` |
| `deploy/helm/pgbouncer/` | In-cluster PgBouncer in transaction mode between the app pool and RDS, off by default (#186); `files/start.sh` builds its config from the runtime Secret | `scripts/deploy-eks.sh` and `scripts/runtime-secret.sh` (`DATABASE_URL` through it, `DATABASE_LISTEN_URL` direct), `.github/workflows/pgbouncer.yml`, `scripts/pgbouncer-test.sh` |
| `deploy/k8s/` | Traefik values (2 replicas, PDB, #187; OTLP tracing behind `tracing.otlp.enabled`, off until #358 is fixed except for the owner's check, #117), RBAC of the CI deployer (incl. `batch/jobs` for the migrate Job; an admin applies it), Cluster Autoscaler (#188) | The EKS cluster and deploy role from `infra/`; the autoscaler's Pod Identity role from `infra/environments/prod/autoscaling.tf` |
| `infra/bootstrap/`, `infra/environments/prod/` | Terraform: state bucket and budget; VPC, EKS (node group 1 to `node_max_size`, VPC CNI prefix delegation, metrics-server, #188), RDS, ECR, ALB, secrets, GitHub OIDC, Route 53 zone and records (apex, `api.`, `dev.`, `obs.`), the wildcard ACM certificate. Tests without AWS: `environments/prod/tests` (Python unittest and offline `terraform test`) | AWS; `environments/prod` keeps its state in the bucket from `bootstrap` |

## Where to make a change

| Change | Files |
|---|---|
| New endpoint | `plan.md` and `openapi.yaml` (a test compares them), `server.go`, handler, test; then `services/api.ts`, `types.ts`, `test/fakeApi.ts` |
| Access rule | `roleSQL` and `effectiveRole` in `documents.go`, the role checks inside write queries, the hub's close calls |
| Sync protocol | `plan.md`, `sync.go`, `protocol.ts`, `provider.ts`, `test/fakeSync.ts`; both sides deploy together, but open tabs stay on the old client |
| Table or column | `schema.sql`: idempotent and additive, because the old pod still runs during a deploy; raise `-- schema-version` by one and add its hash to `schemaPins` in `schema_pin_test.go` (#216); `plan.md` |
| Formatting option | `formatting.ts`, `extensions.ts`, `Toolbar.tsx`, `exportDoc.ts` |
| Environment variable | `main.go` (`configFromEnv`; storage limits in `limits.go`, database pool `DB_*` in `pool.go`, sync memory `SYNC_*` in `synclimits.go`, tracing `OTEL_*` in `tracing.go`, fan-out `SYNC_FANOUT*` and `DATABASE_LISTEN_URL` in `fanout.go`), README, `deployment.yaml` and the values files |
| AWS resource | `infra/`; read `rules.md` first, needs approval |

## Constraints that are easy to break

- The server never decodes Yjs; it stores and relays bytes.
- Someone without a role gets 404, never 403.
- After any change of access, close the affected sockets through the hub's `*Everywhere` functions (`closeDocEverywhere`, `closeUserUnlessRoleEverywhere`, `closeOnLinkChangeEverywhere`), so every pod closes them (#185); the plain functions reach this pod only.
- Remote awareness, comments and formatting are untrusted input: validate them, and never use them as CSS.
- Keep `replicaCount: 1` and the HPA off until #189 turns on `sync.fanout: postgres` with the replicas.
