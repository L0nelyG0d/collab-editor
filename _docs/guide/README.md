# collab-editor guide

A plain-language explanation of the whole project for someone new to it: how it works, what load testing means and what the results were, and where every metric, log, alarm and dashboard lives. Written on 2026-12-17 from the repository at `main` `81df6c9`. Every fact names the file it came from; anything that could not be confirmed from the repository is marked **Not confirmed**.

## Read in this order

| File | What you will learn |
|---|---|
| [01-how-it-works.md](01-how-it-works.md) | The parts (browser, Go backend, PostgreSQL, AWS), what happens when you type, cross-pod sync, background jobs, infrastructure and the CI/CD pipeline, with diagrams |
| [02-load-testing.md](02-load-testing.md) | Every load-testing word explained (VU, concurrency, p95, ramp-up, soak, saturation …), the k6 suite and its tiers, how to run it locally and in GitHub Actions, how to read the output, and the current results |
| [03-metrics-and-observability.md](03-metrics-and-observability.md) | Every metric, log, alarm and dashboard, where it is stored, step-by-step access, and the setup still pending on the owner's side |
| [04-glossary.md](04-glossary.md) | Project terms A to Z |

## The short version

- **What it is:** a real-time collaborative editor. React + TipTap + Yjs in the browser; one Go program for the API, live sync and static files; PostgreSQL 16 as the only data store.
- **Where it runs:** AWS `ap-southeast-2`: ALB → Traefik → one app pod on EKS → RDS `db.t4g.micro`. https://collabeditor.com (prod), https://dev.collabeditor.com (dev), https://obs.collabeditor.com (RED dashboard).
- **Scaling status:** one app pod today. Cross-pod sync over PostgreSQL LISTEN/NOTIFY is built but switched off until #189 turns on replicas.
- **Load tests:** a k6 suite with tiers smoke → 100k. Local runs on 2026-12-13 passed up to **5k**; 10k failed on one machine (the machine itself saturated, and an owner-lock bottleneck since fixed by #180/#181 but not re-measured). The GitHub Actions load-test workflow has **never been run**; 25k-100k are extrapolated only.
- **Observability live today:** CloudWatch alarms → Telegram with an AI diagnosis, ALB and RDS metrics, CloudWatch log groups; since 2026-12-17 Grafana Cloud: pod logs (Loki), pod metrics and the dashboard, and app error counts in the diagnosis. Production traces (Tempo) start with the first deploy that includes #381.
- **Waiting on the owner:** the CloudWatch role for the database panels in Grafana (#381), the RDS slow-query parameters. Steps in [03](03-metrics-and-observability.md#pending-on-your-side-summary).

## Existing detailed documents this guide builds on

| Topic | Document |
|---|---|
| Features, tables, REST API, sync protocol | `_docs/plan.md`, `_docs/openapi.yaml` |
| Which file does what | `_docs/architecture-map.md` |
| Flow through the layers | `_docs/e2e.md` |
| Deploy, roll back, PgBouncer, autoscaling | `_docs/deploy.md` |
| Alarms, on-call, Grafana, traces (full owner steps) | `_docs/alerts.md` |
| Load-test suite and report | `docs/load-testing/README.md`, `docs/load-testing/REPORT.md` |
| Capacity plan for 100k users | `_docs/decisions/0001-capacity-100k.md` (issue #176) |
| Runbooks, postmortem, chaos drills | `docs/infra/` |
| Known problems | `_docs/problems.md` |
| How the team works | `_docs/process.md` |
