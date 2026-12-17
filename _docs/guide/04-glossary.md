# 4. Glossary

Project words in plain language, in alphabetical order. Load-testing terms are also explained in context in [02-load-testing.md](02-load-testing.md).

| Term | Meaning in this project |
|---|---|
| **ACK** | The server's reply "your edit is stored", with its sequence number. When all edits are ACKed the editor shows "Saved". `ws_ack_ms` measures it. |
| **ADR** | Architecture Decision Record: a short file explaining one design decision. In `docs/adr/` and `_docs/decisions/`. |
| **ALB** | AWS Application Load Balancer: the public entry point; it ends HTTPS and forwards traffic to Traefik. Its metrics feed the alarms and the RED dashboard. |
| **Alloy** | Grafana's agent. One pod in namespace `monitoring` that ships pod metrics and logs to Grafana Cloud. |
| **Arrival rate (λ)** | New user sessions per minute in a load test. |
| **AWARENESS** | Sync frame carrying cursors, selections and names. Passed along, never stored. |
| **Backend** | The Go program in `backend/`: REST API, WebSocket sync, job workers, static files. |
| **bcrypt** | Slow-on-purpose password hashing. Makes login/register cost CPU. |
| **Bottleneck** | The first resource that runs out and limits the whole system. |
| **Browser VU** | A real headless Chromium tab driven by k6 to measure page speed (LCP, FCP, INP). |
| **cAdvisor** | Part of the kubelet that reports container CPU and memory; Alloy scrapes it. |
| **Catch-up** | A room re-reading rows from PostgreSQL after it may have missed a cross-pod message. |
| **CI / CD** | Continuous Integration (tests on every change) / Continuous Deployment (automatic deploy after merge). GitHub Actions in `.github/workflows/`. |
| **Circuit breaker** | Code that stops calling a failing outside service (Gemini, Telegram) for a while instead of waiting on it every time. |
| **CloudWatch** | AWS's metrics, logs, alarms and dashboards service. |
| **Close code** | Number sent when a WebSocket closes: 4403 (access changed), 4404 (document deleted), 1009 (frame too large), 1002 (bad frame), 1001 (server going away). |
| **Compaction** | Replacing many stored edit rows with one full snapshot (`COMPACT_REQUEST` → `COMPACT`) after 200+ rows, so opening a document stays fast. |
| **Concurrency** | How many users are active at the same moment. |
| **CRDT** | Conflict-free Replicated Data Type: a data structure where edits from many people merge automatically. Yjs is one. |
| **CSRF guard** | `guardWrites` in `server.go`: refuses writes coming from another website. |
| **Dead job** | A background job that failed 5 times; logged as `job dead`, kept 30 days. |
| **Dev / prod** | Two releases on the same cluster: `collab-dev` (dev.collabeditor.com) and `collab-prod` (collabeditor.com), with separate databases on one RDS instance. |
| **ECR** | AWS Elastic Container Registry: where the app's Docker images are stored, tagged by commit SHA. |
| **EKS** | AWS Elastic Kubernetes Service: the managed Kubernetes cluster running the app. |
| **Error rate** | Share of requests or sockets that failed. |
| **Exit code (load test)** | 0 pass, 99 threshold failed, 107 refused before start, 108 setup stopped. |
| **Fan-out (cross-pod sync)** | Sending each committed edit to the other app pods through PostgreSQL `pg_notify`, so users on different pods see each other. `SYNC_FANOUT=postgres`; currently `off`. |
| **FCP / LCP / INP** | Browser speed scores: first content drawn / main content drawn / delay after a click or key. |
| **Grafana Cloud** | Hosted Grafana (free tier) with Prometheus (metrics), Loki (logs) and Tempo (traces). |
| **Helm / chart** | Kubernetes package tool; the app's chart is `deploy/helm/collab-editor/`. |
| **Hold** | The part of a load test kept at full load. |
| **HPA** | Horizontal Pod Autoscaler: adds pods when CPU is high. Off until #189. |
| **Hub / room** | In `sync.go`: the hub keeps one room per open document; the room (one goroutine) orders and stores that document's edits. |
| **IndexedDB** | Browser database where each opened document is kept for offline use. |
| **Ingress / Traefik** | The in-cluster proxy that routes hosts and paths to the app, adds HSTS, compression and a per-address rate limit (50 req/s). 2 replicas. |
| **Join** | Opening a document over the WebSocket: from connect until `SYNC_DONE`. `ws_join_ms` measures it. |
| **JWT** | Signed token in the session cookie that proves who you are; valid 7 days. |
| **k6** | Open-source load-testing tool from Grafana Labs used by `docs/load-testing/`. |
| **Lease** | Time a worker "owns" a background job; if it dies, another worker takes the job after the lease. |
| **LISTEN / NOTIFY** | PostgreSQL's built-in messaging: one session sends `NOTIFY`, others that `LISTEN` receive it. Used for cross-pod sync. |
| **Little's Law** | L = λ × W: users at once = arrival rate × session length. Used to plan load tiers. |
| **LogQL / PromQL / TraceQL** | Query languages for Loki (logs), Prometheus (metrics) and Tempo (traces). |
| **Loki** | Grafana's log store. |
| **Migrate Job** | Kubernetes Job run by Helm before each deploy (`server migrate`) to update the database schema. |
| **OIDC (GitHub)** | Lets GitHub Actions get short-lived AWS credentials without stored keys. |
| **On-call Lambda / responder** | AWS Lambda `collab-editor-prod-oncall` that posts alarms to Telegram and replies with a diagnosis. |
| **OTLP / OpenTelemetry** | Standard for sending traces; the app can export to Grafana Cloud Tempo. |
| **p50 / p95 / p99** | Percentiles: 50 %, 95 %, 99 % of measurements were at or below this value. |
| **Persona** | A type of simulated user in the load test: reader, editor, power, heavy, browser. |
| **PgBouncer** | Connection pooler between app and database, transaction mode. Off by default (#186). |
| **Pod** | One running copy of the app container in Kubernetes. Production runs 1. |
| **Pool (DB pool)** | The set of database connections a pod keeps open (`DB_MAX_CONNS`, default 10). |
| **Protocol VU** | A k6 virtual user that speaks HTTP and the binary sync protocol directly, without a browser. |
| **PWA** | Progressive Web App: the app shell is cached so the page loads offline. |
| **Ramp-up** | The start of a load test, when load grows from zero to full. |
| **Rate limit** | Cap on attempts per address: login/register in the `rate_limits` table; 50 req/s per address at Traefik. 429 is the "too many requests" answer. |
| **RDS** | AWS managed PostgreSQL. Instance class `db.t4g.micro`. |
| **RED** | Rate, Errors, Duration: the three basic signals of a service. Name of the CloudWatch dashboard. |
| **REST API** | The normal HTTP endpoints under `/api/...`, described in `_docs/openapi.yaml`. |
| **Saturation** | A resource is fully used, so work waits. |
| **Seq / last_seq** | Number of each stored edit in a document; `documents.last_seq` is the newest. Used to heal missed messages. |
| **Shard** | One part of a load test split across machines; each runs 1/N of the users. |
| **Smoke test** | The smallest load-test tier (100 users) to check that everything works. |
| **Snapshot** | The full stored state of a document; edits after it are in `doc_updates`. |
| **SNS** | AWS Simple Notification Service: carries alarm messages to the Lambda. |
| **Soak / spike / stress test** | Long steady run to find leaks / sudden jump in users / growing load until it breaks. This repo has stress-style tiers only. |
| **STATE / SYNC_DONE / UPDATE** | Sync frames: stored state sent on join / end of that state / one edit (Yjs bytes). |
| **sync_stats** | JSON log record every 15 s per pod with socket, room, frame, pool and fan-out counters. |
| **Tempo** | Grafana's trace store. |
| **Terraform** | Tool that creates the AWS resources from code in `infra/`. |
| **Think time** | Pauses between a simulated user's actions. |
| **Threshold** | Pass/fail line on a load-test metric. |
| **Throughput / RPS** | Work done per second / HTTP requests per second. |
| **Tier** | Load-test size by active users: smoke, 1k, 5k, 10k, 25k, 50k, 75k, 100k. |
| **Time compression** | Shorter load-test run (3-min sessions in an 18-min window) with the same concurrency. |
| **Trivy** | Image security scanner used by the Deploy workflow. |
| **VU** | Virtual user in k6. |
| **Yjs** | The CRDT library in the browser that merges edits. The server stores Yjs bytes without reading them. |
