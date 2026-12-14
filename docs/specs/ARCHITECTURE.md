# Architecture

Version 1.0 · checked against `main` on 2026-12-14. File-level detail: [`_docs/architecture-map.md`](../../_docs/architecture-map.md); the flow through every layer: [`_docs/e2e.md`](../../_docs/e2e.md); decisions: [`docs/adr/`](../adr/).

## 1. System context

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

## 2. Components

| Component | Technology | Responsibility |
|---|---|---|
| Web client | React, Vite, TypeScript, TipTap, Yjs, y-indexeddb, PWA | Screens, editor, CRDT document, offline copy, sync provider with retry and coalescing (300 ms) |
| Go server | Go `net/http`, `pgx/v5`, `coder/websocket` | REST API, authentication, role checks, sync hub (one goroutine per open document), compaction, static files, AI actions |
| Database | PostgreSQL 16 (RDS) | Users, documents, update log, snapshots, members, versions, limits counters, rate limits, job locks |
| Ingress | ALB + Traefik | Public entry point, routing to the namespace, edge rate limit |
| Delivery | GitHub Actions, ECR, Helm, Terraform | CI gates, image build and scan, deploy to dev then prod (approved), infrastructure as code |
| Observability | slog JSON logs, Grafana Alloy → Grafana Cloud, CloudWatch | Logs with `request_id`, `trace_id`, `user_id`; RED and USE dashboards; alarms |
| On-call | SNS → Lambda (Python) → Telegram | Pages for down, 5xx and latency, followed by a read-only diagnosis |

One Go process serves the API, the WebSocket and the built frontend from one origin, so the session cookie and the CSRF check need no cross-origin setup ([ADR-0003](../adr/0003-single-go-binary-and-cookie-session.md)).

## 3. Key flows

### Request

`guardWrites` (foreign `Origin` → 403, non-JSON body → 415) → `requireAuth` (JWT in the `session` cookie) → handler → `loadDocument` derives the role on every request (no role → 404, too low → 403) → SQL. Writes that race with access changes re-check the role inside their SQL statement.

### Live editing

```mermaid
sequenceDiagram
  participant A as Editor A
  participant S as Go sync room
  participant DB as PostgreSQL
  participant B as Editor B
  A->>S: connect /api/documents/{id}/ws (cookie, Origin)
  S->>DB: read snapshot + log rows
  S-->>A: STATE, SYNC_DONE
  A->>S: UPDATE (local and offline changes)
  S->>DB: one statement: role re-check, storage check, insert row
  S-->>A: ACK (seq)
  S-->>B: UPDATE (seq)
  Note over S,A: after 200 rows: COMPACT_REQUEST → COMPACT → new snapshot
```

The server stores Yjs updates without decoding them; merge happens in the clients ([ADR-0001](../adr/0001-yjs-crdt-with-opaque-server-log.md), [ADR-0002](../adr/0002-update-log-with-client-compaction.md)). "Saved" in the UI means every local change has an ACK.

### Delivery

Pull request → CI (Go tests with PostgreSQL and `-race`, frontend tests, lint, Semgrep, gitleaks, OpenAPI and type drift, dead code, container build) → QA, red-team and review → merge → image tagged with the commit, Trivy scan, ECR → dev → approved prod. Helm rolls back a release whose pod does not become ready. The server applies `schema.sql` at start only when its version is newer ([ADR-0007](../adr/0007-versioned-schema-gate.md)).

## 4. Deployment

| Item | Value |
|---|---|
| Cloud | AWS, region `ap-southeast-2`, Terraform in `infra/` ([ADR-0006](../adr/0006-aws-eks-rds-terraform-helm.md)) |
| Cluster | EKS, one `t3.small` node; namespaces `collab-prod`, `collab-dev`, `traefik`, `monitoring` |
| App | One replica in prod; image built once per commit, non-root, read-only root filesystem |
| Database | RDS PostgreSQL `db.t4g.micro`; dev uses its own database on the same instance |
| Secrets | Secrets Manager → Kubernetes Secret written at deploy; GitHub reaches AWS through OIDC only |
| Domain and TLS | Pending (#11): today the ALB address over plain HTTP |

## 5. Security

- Session: JWT (HS256, 7 days) in an HttpOnly, SameSite=Lax cookie, Secure in production; bcrypt password hashes.
- CSRF: SameSite cookie plus the `Origin` and `Content-Type` checks on every write.
- Authorization: role derived per request; a missing role answers 404 so a document's existence is not revealed.
- Abuse limits: login and register attempts per address, username and pair, shared by all pods in PostgreSQL ([ADR-0004](../adr/0004-postgresql-as-the-only-stateful-store.md)); storage and membership limits; frame size limit of 1 MiB.
- Supply chain: pinned actions and dependencies, Trivy on the image, Semgrep and gitleaks in CI, a red-team review step for application code.
- Known accepted risk: editors are trusted to send well-formed Yjs data ([ADR-0005](../adr/0005-trusted-editors.md)).

## 6. External APIs

| API | Use | Resilience | Tests |
|---|---|---|---|
| Gemini (Google AI) | AI actions: summarize, improve (#264, PR #265 in review) | 10 s timeout per try, 2 retries on 429/5xx/timeouts, circuit breaker 5 failures → 30 s open | local fake server in CI ([ADR-0010](../adr/0010-external-api-resilience.md)) |
| Telegram Bot API | Alert pages and diagnoses from the Lambda (#70, #71) | Every page is sent before any diagnosis (#109); each outside read has its own deadline (#136, #137) | Python unit tests in `infra/lambda/oncall/tests`, deterministic evals in `evals/` (#155) |

## 7. Observability

Structured JSON logs carry `request_id`, `trace_id` and, once signed in, `user_id`; handler panics are logged with them (#114, #121, #140). Grafana Alloy ships pod logs and metrics to Grafana Cloud (#116). CloudWatch holds the RED dashboard from ALB metrics (#115), RDS logs (#141) and the three alarms that page Telegram ([ADR-0009](../adr/0009-alerts-to-telegram-with-ai-responder.md)). Distributed tracing is planned (#117).

## 8. Scaling state

Built: paged document list on indexes (#179), O(1) storage check on live writes (#180, #213), client coalescing (#181, #218), shared rate limits and a single purge job across pods (#183, #217), configurable pool (#177), optional PgBouncer ([ADR-0008](../adr/0008-pgbouncer-transaction-mode.md)), load-test suite for 1K–100K users (#175, #194, #202).

In progress: cross-pod sync fan-out (#184, #185), sync memory bounds (#182), replicas with HPA and node autoscaling (#187–#189). Until they land, sync rooms live in one process, which is why production runs one replica. The capacity plan is the open ADR #176.

## Change log

- 1.0 (#268): first version.
