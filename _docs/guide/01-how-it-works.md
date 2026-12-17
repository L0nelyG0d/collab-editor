# 1. How collab-editor works, end to end

A plain-language tour of the system. Every fact here was read from the repository on 2026-12-17 (main at `81df6c9`); the file or document it comes from is named in brackets so you can check it. Words in *italics* are explained in the [glossary](04-glossary.md).

## In one paragraph

People open the web app in a browser, log in, and edit documents together in real time. The browser talks to **one Go program** (the *backend*) in two ways: normal web requests (*REST API*) for things like "list my documents", and a long-lived *WebSocket* for live typing. The backend stores everything in **one PostgreSQL database**. In production all of this runs on **AWS**: a load balancer and the Traefik proxy in front, the Go program in a *Kubernetes* (EKS) *pod*, and PostgreSQL on Amazon RDS. GitHub Actions tests every change and deploys it. [README.md, `_docs/architecture-map.md`, `_docs/e2e.md`]

## The big picture

```mermaid
flowchart LR
    subgraph Browser
      UI["React + TipTap editor"]
      YD["Y.Doc (Yjs CRDT)"]
      IDB[("IndexedDB<br/>offline copy")]
    end
    subgraph AWS["AWS ap-southeast-2"]
      ALB["Application Load Balancer<br/>(HTTPS)"]
      TR["Traefik ingress<br/>(2 replicas, edge rate limit)"]
      subgraph Pod["App pod (Go, one process)"]
        API["REST API handlers"]
        HUB["Sync hub -> rooms<br/>(one goroutine per document)"]
        JOBS["Job workers (2 per pod)"]
        STATIC["Built frontend files"]
      end
      RDS[("PostgreSQL 16 on RDS<br/>db.t4g.micro")]
      PGB["PgBouncer<br/>(optional, off by default)"]
    end
    UI <--> YD
    YD <--> IDB
    UI -- "HTTPS (REST)" --> ALB
    YD <-- "WSS (sync frames)" --> ALB
    ALB --> TR
    TR --> API
    TR <--> HUB
    TR --> STATIC
    API --> RDS
    HUB <--> RDS
    JOBS <--> RDS
    API -.-> PGB -.-> RDS
    RDS -. "LISTEN/NOTIFY<br/>(only with SYNC_FANOUT=postgres)" .-> HUB
```

Hostnames [README.md, `_docs/deploy.md` "Hostnames"]:

| Address | What it is |
|---|---|
| https://collabeditor.com | Production app |
| https://api.collabeditor.com | The same production app (API name) |
| https://dev.collabeditor.com | Dev release `collab-dev`, its own database |
| https://obs.collabeditor.com | Redirect to the CloudWatch RED dashboard (needs an AWS console login) |

## The parts, one by one

### Frontend (what runs in the browser) — `frontend/src/`

- **React + Vite + TypeScript** build the pages: login, register, dashboard, trash, editor (`App.tsx`).
- **TipTap** is the rich-text editor; its document schema is in `editor/extensions.ts`.
- **Yjs** keeps the document as a *CRDT* (`Y.Doc`), so two people typing at once never overwrite each other; changes merge automatically.
- `collab/provider.ts` (`CollabProvider`) is the custom code that connects the `Y.Doc` to the server's WebSocket, retries with backoff, sends offline edits when back online, and *batches keystrokes* (one UPDATE per 300 ms window, #181).
- `collab/indexedDbStore.ts` keeps an offline copy of each opened document in the browser (*IndexedDB*). A *PWA* app shell lets the page reload without internet.
- `services/api.ts` holds every REST call.

[`_docs/architecture-map.md` "Frontend"]

### Backend (one Go program) — `backend/`

One Go process (one package `main`) does all of this:

| Job | File(s) |
|---|---|
| Start, read settings from environment variables, graceful shutdown | `main.go` |
| All URL routes, CSRF guard, `/healthz` | `server.go` |
| Register, log in, log out, session cookie (JWT) | `auth.go` |
| Login/register rate limits stored in PostgreSQL | `ratelimit.go` |
| Documents: create, list, rename, trash, roles | `documents.go`, `doclist.go` |
| Members, link access, access requests, ownership transfer | `members.go`, `access.go` |
| Named versions | `versions.go` |
| Live editing (sync protocol, rooms, compaction) | `sync.go`, `syncjoin.go`, `synclimits.go` |
| Cross-pod sync over PostgreSQL LISTEN/NOTIFY | `fanout.go` |
| Background job queue | `jobs.go` |
| JSON logs, traces | `logging.go`, `tracing.go` |
| Periodic `sync_stats` metrics record | `sync_stats.go` |
| AI actions (Gemini) and Telegram notifications | `ai.go`, `telegram.go` |
| Serving the built frontend | `static.go` |
| Database schema, applied by `server migrate` | `db/schema.sql`, `store.go` |

The same program also serves the built React files, so in production the page and the API share one address. [`_docs/architecture-map.md` "Backend"]

### Database — PostgreSQL 16 (RDS in production)

PostgreSQL is the **only place data lives** (ADR 0004). The main tables in `backend/db/schema.sql`:

| Table | Holds |
|---|---|
| `users` | Accounts (password stored as a bcrypt hash) |
| `documents` | One row per document, including its latest `snapshot` and `last_seq` (the number of the newest edit) |
| `doc_updates` | The log of edits after the snapshot, one row per UPDATE, numbered by `seq` |
| `doc_members` | Who has which role (editor or viewer) on which document |
| `doc_versions` | Named versions (saved copies) |
| `access_requests` | "Ask for access" requests |
| `user_usage` | Per-owner storage counters, kept by triggers |
| `rate_limits` | Login/register attempt counters shared by all pods |
| `jobs`, `job_runs` | Background job queue |
| `join_pins` | Bookkeeping used while a client joins a document (see `syncjoin.go`) |

Production and dev share **one RDS instance** (`db.t4g.micro`, default in `infra/environments/prod/variables.tf`) with separate databases. [`_docs/decisions/0001-capacity-100k.md`, README "Cross-pod sync"]

## Data flow: what happens when you type

```mermaid
sequenceDiagram
    participant A as Alice's browser
    participant R as Room (Go goroutine for the document)
    participant DB as PostgreSQL
    participant B as Bob's browser
    A->>R: open WebSocket /ws (session cookie checked, role checked)
    R->>DB: read snapshot + log rows (in pieces)
    R-->>A: STATE frames ... then SYNC_DONE
    A->>R: UPDATE (anything offline the server lacks)
    Note over A: Alice types; keys in one 300 ms window become one UPDATE
    A->>R: UPDATE (Yjs bytes, opaque to the server)
    R->>DB: one transaction: re-check role, last_seq+1, insert doc_updates row
    R-->>A: ACK (seq)  -> editor shows "Saved"
    R-->>B: UPDATE broadcast -> Bob sees the text
    A->>R: AWARENESS (cursor) - relayed, never stored
    R-->>B: AWARENESS
    Note over R,DB: After 200+ log rows the server sends COMPACT_REQUEST,<br/>a writer answers COMPACT (full state), the snapshot is replaced
```

Step by step [`_docs/e2e.md` "Live editing", README "Architecture"]:

1. The editor page loads the document over REST (`GET /api/documents/{id}`), then opens the sync WebSocket.
2. The server's **room** for that document (one goroutine per document, so edits get one clear order) sends the stored state as `STATE` frames: the snapshot first, then the log rows, then `SYNC_DONE`.
3. The browser sends back, as one `UPDATE`, whatever it has that the server does not (this is how offline edits arrive).
4. Each later `UPDATE` is committed in **one database transaction** (role re-checked inside it, #180), then `ACK`ed to the sender (the "Saved" status) and **broadcast** to everyone else in the room.
5. Cursors and names (`AWARENESS`) are passed along but never stored.
6. **Compaction:** after more than 200 log rows, the server asks a writer for the full state (`COMPACT_REQUEST` → `COMPACT`), saves it as the new snapshot and deletes the rows it covers. This keeps joins fast.

Important rule: **the server never decodes Yjs data.** It stores and relays bytes in order. [README "Design decisions"]

Close codes the browser can see: `4403` role changed or viewer tried to write; `4404` document deleted; `1009` frame too large; `1002` malformed frame; `1001` server shutting down (clients reconnect).

### Limits that keep a pod's memory safe (#182)

| Setting | Default | Meaning |
|---|---|---|
| `SYNC_MAX_JOINS` | 32 | Joins (document opens) streaming at the same time per pod; more wait in line |
| `SYNC_MAX_JOIN_MB` | 64 | Memory budget for opening states in flight |
| `SYNC_MAX_QUEUED_MB` | 8 | Cap on data queued for slow clients |
| `SYNC_CLOSE_WINDOW` | 5s | On shutdown, sockets are closed in random batches over this window |

[README "Configuration", "Sync memory"]

## Cross-pod sync (for more than one app pod)

A room lives in one pod's memory. If users of the same document were connected to **different pods**, they would not see each other's typing. The fix (#184, ADR 0001) is PostgreSQL **LISTEN/NOTIFY**:

```mermaid
flowchart LR
    subgraph P1["Pod 1"]
      R1["Room doc 42"] --> PUB1["Publisher<br/>(flush every 15 ms)"]
      L1["Listener"] --> R1
    end
    subgraph P2["Pod 2"]
      R2["Room doc 42"] --> PUB2["Publisher"]
      L2["Listener"] --> R2
    end
    PUB1 -- "pg_notify('collab_sync', signed payload)" --> PG[("PostgreSQL")]
    PUB2 -- "pg_notify" --> PG
    PG -- "LISTEN (one direct connection per pod)" --> L1
    PG -- "LISTEN" --> L2
```

- After a write commits, the pod sends `{doc, seq, update}` (or just a reference if the update is over 2 KiB) through `pg_notify` every 15 ms (`SYNC_FANOUT_FLUSH`).
- Each pod has **one listener connection** (`DATABASE_LISTEN_URL`, always direct to RDS) and passes what it hears to its rooms.
- Notifications are only **hints**: payloads are HMAC-signed, a lost one is healed from the database by `seq`, and every 5 s each pod compares its rooms with `documents.last_seq` and catches up.
- Access changes (member removed, role changed, document deleted) also travel this way, so every pod closes the right sockets.

**Current state: switched off.** `values.yaml` has `sync.fanout: "off"` and `replicaCount: 1`. Turning on replicas + fan-out is issue #189. [README "Cross-pod sync", `deploy/helm/collab-editor/values.yaml`]

## Database connections and PgBouncer

- Each pod has a connection pool (`DB_MAX_CONNS`, default 10).
- **PgBouncer** (`deploy/helm/pgbouncer/`, #186) can sit between the pods and RDS in *transaction mode* to keep RDS connections fixed (prod 40, dev 10). It is **off by default**. Session-level things (LISTEN, session locks) always use the direct `DATABASE_LISTEN_URL`.

[README "Database connections", `_docs/deploy.md` "PgBouncer"]

## Background jobs

Work that should not run inside a web request goes into the `jobs` table (#193):

- Every pod runs **2 workers**; an idle worker checks every 5 s with `SELECT ... FOR UPDATE SKIP LOCKED`, so two workers never take the same job.
- A taken job has a *lease*; if the pod dies, another worker retries it. Failures retry after 10 s, doubling up to 30 min; after 5 attempts the job is `dead` (logged as `job dead`).
- **Jobs today:** only `purge_trash`, hourly: deletes documents trashed over 30 days ago, expired `rate_limits` rows and old finished jobs.

Check it in SQL: `SELECT kind, state, count(*) FROM jobs GROUP BY 1, 2;` [README "Background jobs"]

## Security in short

- Session is a JWT in an HttpOnly cookie (`__Host-session` over HTTPS), 7 days.
- Writes from a foreign `Origin` are refused (CSRF guard).
- Someone without access gets **404**, never 403, so documents cannot be discovered.
- Login and register are rate limited per address (stored in `rate_limits`); the ingress limits each address to 50 requests per second.

[`_docs/e2e.md` "Authorization", `docs/load-testing/README.md` "Rate limits"]

## Infrastructure (AWS, Terraform, Helm)

| Piece | Where it is defined |
|---|---|
| VPC, EKS cluster, node group (`t3.small` by default, `node_max_size` default 2, Cluster Autoscaler), RDS, ECR, ALB, secrets, GitHub OIDC roles, Route 53, ACM certificate | `infra/environments/prod/` (Terraform), state bucket in `infra/bootstrap/` |
| CloudWatch alarms, SNS, on-call Lambda | `infra/environments/prod/alerts.tf`, `infra/lambda/oncall/` |
| CloudWatch RED dashboard | `infra/environments/prod/red_dashboard.tf` |
| App Kubernetes objects (Deployment, Ingress, migrate Job, limits) | `deploy/helm/collab-editor/` (values for dev, prod, load test) |
| PgBouncer | `deploy/helm/pgbouncer/` |
| Traefik, Alloy, RBAC, Cluster Autoscaler | `deploy/k8s/` |
| Grafana dashboard JSON | `deploy/grafana/collab-editor-prod.json` |

Region: `ap-southeast-2` (Sydney). Changes to AWS need the owner's approval (`_docs/rules.md`). [`_docs/architecture-map.md` "Delivery"]

## CI/CD: from a pull request to production

```mermaid
flowchart LR
    PR["Pull request"] --> CI["CI workflow<br/>backend, frontend, openapi,<br/>chart, workflows, secret-scan, container"]
    PR --> Q["Quality workflow<br/>go-lint, ts-lint, dead-code, SAST, pr-metadata"]
    PR --> CT["Contract workflow"]
    CI -- "merge to main, CI green" --> D1["Deploy: build image,<br/>scan, push to ECR"]
    D1 --> DEV["deploy-dev<br/>(collab-dev)"]
    DEV --> APPROVE{"Human approves<br/>'production' environment"}
    APPROVE --> PROD["deploy-prod<br/>(collab-prod) + smoke test"]
    D1 --> SUP["supersede: cancel older<br/>waiting runs"]
```

Workflows in `.github/workflows/`:

| Workflow | When it runs | What it does |
|---|---|---|
| `ci.yml` (CI) | every PR and push to `main` | gofmt, vet, Go tests with race detector against PostgreSQL, frontend tests + build, bundle budget, load-test suite unit tests, OpenAPI lint, Helm chart tests, workflow lint, gitleaks secret scan, image build + scan |
| `quality.yml` | PRs and `main` | Go and TypeScript lint, dead code, Semgrep SAST, PR metadata |
| `contract.yml` | PRs and `main` | OpenAPI ↔ frontend types |
| `e2e.yml` | push to `main`, manual | Playwright browser flows |
| `deploy.yml` (Deploy) | after green CI on `main`, or manual | build, Trivy scan, ECR push, deploy dev, approval, deploy prod, smoke test |
| `helm.yml` | chart changes on `main` | render the chart |
| `oncall.yml` | infra changes | Lambda unit tests, `terraform validate` |
| `pgbouncer.yml` | backend/pgbouncer changes, also scheduled | backend tests through PgBouncer |
| `ai-evals.yml` | eval or Lambda changes | AI on-call evals |
| `loadtest.yml` | **manual only** | k6 load test inside GitHub runners (see [load testing](02-load-testing.md)) |

Deploy details [`_docs/deploy.md` "Normal deploy"]:

1. One image per commit (tag = commit SHA), Trivy blocks CRITICAL and fixable HIGH findings, ECR tags are immutable. AWS access uses GitHub OIDC (no stored keys).
2. Before pods change, the Helm hook Job `collab-editor-migrate` runs `server migrate` on direct RDS; if it fails, the old pods keep serving and Helm rolls back.
3. Prod needs a reviewer to approve the `production` environment, never the person who started the run.
4. Roll back: `helm -n collab-prod rollback collab-editor`.

## Where to read more

- Contracts and the full sync protocol: `_docs/plan.md`, `_docs/openapi.yaml`
- Which file does what: `_docs/architecture-map.md`
- Deploy, roll back, troubleshoot: `_docs/deploy.md`
- Decisions: `docs/adr/`, `_docs/decisions/0001-capacity-100k.md`
- Runbooks and the chaos drills: `docs/infra/`
