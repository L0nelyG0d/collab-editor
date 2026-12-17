# Infrastructure: summary sheet (Part 3)

collab-editor: a real-time collaborative document editor. This sheet lists what is running in production on 2026-12-17 and where the evidence is. It is for grading reference and is not part of the 7-minute talk.

## Production at a glance

```mermaid
flowchart LR
    U[Browser] -->|HTTPS / WSS| ALB[AWS ALB<br/>ACM wildcard cert]
    ALB --> T[Traefik x2<br/>rate limit, HSTS,<br/>gzip/Brotli]
    T --> P[collab-editor pod<br/>Go API + sync rooms<br/>+ built React app]
    P --> DB[(RDS PostgreSQL 16<br/>db.t4g.micro)]
    P -. optional .-> PGB[PgBouncer] -.-> DB
    P -->|OTLP traces| G[Grafana Cloud<br/>Tempo, Loki]
    CW[CloudWatch alarms<br/>+ canary] --> L[Lambda AI on-call] --> TG[Telegram]
    GH[GitHub Actions<br/>OIDC] --> ECR[ECR] --> EKS[EKS: collab-prod,<br/>collab-dev]
```

Hosts: `collabeditor.com` and `api.` (prod), `dev.` (dev namespace), `obs.` (redirects to the dashboard). The instructor approved `.com` instead of `.kz` on 2026-12-14 (`_docs/rules.md`).

## Requirement checklist

✅ done with evidence · ⚠️ partly done · ❌ not done

| Req. | Item | Status | Evidence |
|---|---|:-:|---|
| §3.1 | Domain and DNS separation (prod, api, dev, obs) | ✅ | #289, PR #293; Route 53 in `infra/environments/prod` |
| §3.1 | `.kz` domain | ⚠️ | `.com` approved by the instructor (`_docs/rules.md`) |
| §3.2 | TLS everywhere, HTTP→HTTPS, HSTS, SSL Labs A+ | ✅ | `docs/infra/tls-proof.png`, `tls-proof-endpoints.png`; #277, #284 |
| §3.3 | Traefik ingress, per-IP rate limit, body caps, security headers | ✅ | #187, `deploy/helm/collab-editor/templates/ingress.yaml`, `backend/static.go` (CSP, X-Frame-Options) |
| §3.3 | Gzip/Brotli, WebSocket pass-through | ✅ | #341, PR #364 |
| §3.4 | ECR + EKS, Helm, separate dev/prod namespaces | ✅ | ADR 0006, `deploy/helm/collab-editor/`, `scripts/deploy-eks.sh` |
| §3.4 | Hardened multi-stage image, non-root, distroless | ✅ | `Dockerfile` |
| §3.4 | Image scan in CI, any CRITICAL blocks | ✅ | #323, PR #324 |
| §3.4 | Liveness, readiness and startup probes; CPU and memory limits | ✅ | `templates/deployment.yaml`; #319 |
| §3.4 | HPA and PDB running | ⚠️ | Templates exist. Production keeps 1 replica until #189. Cross-pod sync (#184) and closes (#185) are merged |
| §3.5 | Traces proxy → API → DB | ✅ | #117 (PR #348); traces on in prod via Grafana Cloud (#381, PR #382) |
| §3.5 | Structured JSON logs with `trace_id`, `user_id` | ✅ | #114; `docs/infra/observability/loki-log-trace-user.png` |
| §3.5 | RED dashboard, database and pod panels | ✅ | #115; `docs/infra/observability/dashboard-*.png` (PR #384) |
| §3.5 | SLO alerts to phone + AI on-call diagnosis | ✅ | #70, #71; canary #369 (PR #379) |
| §3.5 | Diagnosis includes app logs | ❌ | #370 open |
| §3.6 | Terraform for VPC, EKS, RDS, ECR, IAM, DNS, TLS | ✅ | `infra/`; remote state in `infra/bootstrap` |
| §3.6 | Terraform plan previews on PRs | ❌ | #342 open |
| §3.6 | Zero-downtime deploy, rollback on failed rollout | ✅ | `helm --rollback-on-failure --wait` in `scripts/deploy-eks.sh`; #281 (stale deploy guard) |
| §3.6 | Connection pooling | ✅ | PgBouncer chart #186 (off by default), pool stats #191 |
| §3.6 | Async queue | ✅ | PostgreSQL job queue, #193 (PR #329) |
| §3.6 | Forward-only migrations as a pre-deploy Job | ✅ | #295 |
| §3.6 | Daily backups and a restore drill | ✅ | #343; `docs/infra/backup-restore-drill.md`: restored in 11 min 39 s, 24 of 24 documents identical |
| §3.6 | Secrets Manager, GitHub OIDC (no static keys) | ✅ | #44, #296 |
| §3.6 | Chaos Game Day (2+ drills), postmortem, runbooks | ✅ | #344; `docs/infra/chaos-game-day.md`, `postmortem-01.md`, `RUNBOOKS.md` |
| §3.6 | Billing budget alert | ✅ | `aws_budgets_budget` in `infra/bootstrap/main.tf` |
| §3.6 | Monthly cost report | ✅ | #345; `docs/infra/finops.md`: ≈ $153 a month at idle with WAF |
| §3.6 | WAF / DDoS protection | ✅ | AWS WAF live: 10,000 requests / 5 min per address blocks; common rules count only. Shield Standard and Traefik limits remain on (#345) |

## Chaos Game Day results (from `docs/infra/chaos-game-day.md`)

| Drill | Failure | Outage | Phone alert after first failure | Recovery |
|---|---|---|---|---|
| 1B repeat (2026-12-17) | No app pod | 5m40s (on purpose) | **70 s** (canary) | manual restore |
| 3 (2026-12-17) | Database closed, then reopened | 1m56s | **89 s** (canary) | pod recovered by itself |
| 2 (2026-12-16) | AI provider fails | single route | 5m27s (slow ALB metric; #369) | restored |

Open findings from the drills: #369 (single-route errors page slowly) and #370 (no app logs in the diagnosis).

## Next steps

1. #189: run 2 to 10 replicas with HPA and PDB. Cross-pod sync is ready behind `SYNC_FANOUT=postgres`.
2. #342: add Terraform plan previews.
3. #370: add app logs to the on-call diagnosis.
