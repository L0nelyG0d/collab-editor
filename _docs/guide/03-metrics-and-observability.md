# 3. Metrics, logs, alarms and dashboards: where they are and how to open them

Everything the project measures or records, where it lives, and step by step how to see it. Facts come from `_docs/alerts.md`, `_docs/deploy.md`, `_docs/problems.md`, `infra/environments/prod/*.tf`, `deploy/grafana/`, `deploy/k8s/alloy-values.yaml` and `backend/*.go` (read 2026-12-17, main at `81df6c9`). Anything the repository could not confirm is marked **Not confirmed**.

*Observability* means being able to see what a running system is doing. It has three kinds of signal:

- **Metrics:** numbers over time (requests per second, CPU %, error rate).
- **Logs:** text records of single events ("request X answered 500").
- **Traces:** the path of one request through the parts (proxy → app → database), with timings.

## The map

```mermaid
flowchart LR
    subgraph App["App pod (Go)"]
      LOG["JSON logs on stdout<br/>(http request, sync_stats, job ...)"]
      OTEL["OTLP traces<br/>(off until owner step)"]
    end
    ALB["ALB"] -- "metrics every minute" --> CW["CloudWatch metrics"]
    RDSI[("RDS")] -- "metrics" --> CW
    RDSI -- "PostgreSQL log" --> CWL["CloudWatch Logs"]
    CW --> ALARMS["3 CloudWatch alarms"]
    CW --> RED["CloudWatch RED dashboard<br/>(obs.collabeditor.com)"]
    ALARMS --> SNS["SNS topic"] --> LAMBDA["On-call Lambda"] --> TG["Telegram group"]
    LAMBDA --> CWL
    LOG --> ALLOY["Grafana Alloy pod"]
    KUBELET["kubelet / cAdvisor<br/>(pod CPU, memory)"] --> ALLOY
    ALLOY --> PROM["Grafana Cloud Prometheus"]
    ALLOY --> LOKI["Grafana Cloud Loki"]
    OTEL --> TEMPO["Grafana Cloud Tempo"]
    CW -. "CloudWatch data source" .-> GDASH["Grafana dashboard<br/>pods and database"]
    PROM --> GDASH
    LOKI -. "error counts" .-> LAMBDA
    K6["k6 load tests"] --> ART["results/ folder,<br/>GitHub Actions artifacts"]
```

## Quick table: every signal and where to find it

| # | Signal | Produced by (code) | Stored in | How to open | State |
|---|---|---|---|---|---|
| 1 | ALB request rate, 5xx, latency p50/p95/p99, healthy hosts | AWS load balancer | CloudWatch metrics (`AWS/ApplicationELB`) | RED dashboard, or CloudWatch → Metrics | live |
| 2 | **RED dashboard** `collab-editor-prod-red` | `infra/environments/prod/red_dashboard.tf` | CloudWatch Dashboards | https://obs.collabeditor.com (AWS login) | defined in Terraform; applied status **not confirmed** from the repo |
| 3 | **Alarms**: prod down, 5xx rate, latency p95 | `infra/environments/prod/alerts.tf` | CloudWatch Alarms | CloudWatch → Alarms; pages in Telegram | live (chaos drills of 2026-12-16 paged Telegram, `docs/infra/chaos/`) |
| 4 | **On-call diagnosis** replies | `infra/lambda/oncall/` | Telegram group + Lambda logs `/aws/lambda/collab-editor-prod-oncall` (14 days) | Telegram; `aws logs tail` | live, but **without app log evidence** (Loki not configured, P-37 / #370) |
| 5 | RDS metrics: CPU, connections, free memory | AWS RDS | CloudWatch metrics (`AWS/RDS`) | RDS console → Monitoring; Grafana DB row | live |
| 6 | **PostgreSQL log** (errors, slow statements > 250 ms once #190 parameters are applied) | RDS | CloudWatch Logs `/aws/rds/instance/collab-editor-prod/postgresql` (7 days) | CloudWatch → Log groups | log group defined; slow-query part depends on owner apply (`_docs/deploy.md` "Database parameters") |
| 7 | EKS control-plane log | EKS | CloudWatch Logs `/aws/eks/collab-editor-prod/cluster` (7 days) | CloudWatch → Log groups | defined in `main.tf` |
| 8 | **App request logs** (`http request`: method, route, status, duration_ms, request_id, trace_id, user_id) | `backend/logging.go` | pod stdout → Loki (if Alloy installed) | `kubectl logs`; Grafana Explore → Loki | stdout: live; Loki: **not confirmed** |
| 9 | **`sync_stats`** every 15 s (sockets, rooms, frames, pool, fan-out counters) | `backend/sync_stats.go` | pod stdout → Loki | `kubectl logs ... | grep sync_stats`; LogQL below | same as 8 |
| 10 | Job queue logs (`job failed; retrying`, `job dead`) + `jobs` table | `backend/jobs.go` | stdout/Loki + PostgreSQL | LogQL or SQL below | live |
| 11 | Pod CPU, memory, throttling, OOM, restarts, node % | kubelet cAdvisor, scraped by Alloy | Grafana Cloud Prometheus | Grafana dashboard "collab-editor prod: pods and database" | **owner setup pending/not confirmed** |
| 12 | Traces (request → SQL spans) | `backend/tracing.go` | Grafana Cloud Tempo | Grafana Explore → Tempo | **off** until the owner steps |
| 13 | `/healthz` | `backend/server.go` | live answer (200 or 503) | `curl https://collabeditor.com/healthz` | live |
| 14 | Load-test metrics | `docs/load-testing/k6/` | `docs/load-testing/results/`; GitHub Actions artifacts | open the files; Actions run page | local results only |
| 15 | CI/CD results | `.github/workflows/` | GitHub Actions | Actions tab | live |
| 16 | AWS cost budget alert | `infra/bootstrap/main.tf` (`aws_budgets_budget`) | AWS Budgets, e-mail | AWS console → Billing → Budgets | defined in Terraform |
| 17 | AI agent cost (FinOps) dashboard | `tools/finops-dashboard/` | generated locally | `_docs/finops-dashboard.md` | local tool |

The rest of this page explains each one and how to open it.

---

## 1-2. CloudWatch RED dashboard (Rate, Errors, Duration)

**What:** five panels built from the load balancer's own metrics: requests per second; 5xx per minute; total 5xx rate (ALB + app); `TargetResponseTime` p50/p95/p99; healthy targets. It sees only production (dev has no public Ingress). [`red_dashboard.tf`]

**How to open:**
1. Go to https://obs.collabeditor.com. Traefik answers with a redirect to the AWS console (`obs.redirectURL` in `values-prod.yaml`).
2. Log in to the AWS account (region `ap-southeast-2`).
3. Or open it directly: AWS console → CloudWatch → Dashboards → `collab-editor-prod-red`. Terraform prints the link: `terraform -chdir=infra/environments/prod output red_dashboard_url`.

Note: for WebSocket connections, "response time" is the time to the `101` upgrade, not the editing session. CloudWatch dashboards and `GetMetricData` calls may cost a few cents beyond the free allowance.

## 3. Alarms (phone alerts to Telegram)

| Alarm | Fires when |
|---|---|
| `collab-editor-prod-canary-down` | the public `/healthz` fails in two 30 s periods in a row (probed every 15 s, `canary.tf`, #369) |
| `collab-editor-prod-canary-silent` | the canary published no results in two 5-minute periods; not an outage |
| `collab-editor-prod-down` | healthy targets < 1 for 1 minute (missing data counts as down) |
| `collab-editor-prod-5xx-rate` | 5xx > 5 % in 2 of 3 minutes, only minutes with ≥ 20 requests |
| `collab-editor-prod-latency-p95` | `TargetResponseTime` p95 > 1 s in 3 of 5 minutes |

Thresholds are Terraform variables (`alert_5xx_percent`, `alert_min_requests_per_minute`, `alert_latency_p95_seconds`). Each alarm sends 🔴 ALARM and ✅ OK.

Path: CloudWatch alarm → SNS topic `collab-editor-prod-alerts` → Lambda `collab-editor-prod-oncall` → Telegram group "collab-editor alerts". [`_docs/alerts.md`]

**How to see them:**
- Telegram group "collab-editor alerts".
- AWS console → CloudWatch → **Alarms** → filter `collab-editor-prod`.
- Test the whole chain (returns to OK by itself):
  ```sh
  aws cloudwatch set-alarm-state --profile collab --region ap-southeast-2 \
    --alarm-name collab-editor-prod-5xx-rate --state-value ALARM --state-reason "Test alert"
  ```

**Known issue (P-36 / #369):** in the 2026-12-16 drills the pages took 3 m 46 s and 5 m 27 s, longer than the 2-minute target. The canary alarm fixes this for full outages: 70 s in the repeat of 2026-12-17. The 5xx alarm stays slow.

## 4. On-call Lambda (AI responder) and its logs

For each 🔴 page the Lambda replies with a 🩺 diagnosis: ALB metrics of the last 15 min, the last production deploy and its diff, newest commits, rule-based cause and, if a Gemini key is set, a short AI summary. [`_docs/alerts.md` "AI On-Call Responder"]

**Lambda logs:**
```sh
aws logs tail /aws/lambda/collab-editor-prod-oncall --profile collab --region ap-southeast-2 --since 10m
```
or CloudWatch → Log groups → `/aws/lambda/collab-editor-prod-oncall` (kept 14 days).

**Pending on your side (P-37 / #370):** the diagnosis says `Logs unavailable: not configured`. To add app error counts from Loki:
1. Grafana Cloud → Administration → Access policies → new policy, scope `logs:read` only, name `collab-editor-oncall-read`, create a token.
2. Store it: `read -rs LOKI_TOKEN` then `aws ssm put-parameter --profile collab --region ap-southeast-2 --name /collab-editor-prod/oncall/loki-read-token --type SecureString --value "$LOKI_TOKEN"` then `unset LOKI_TOKEN`.
3. In your local, git-ignored `infra/environments/prod/terraform.tfvars`: `oncall_loki_url = "https://logs-prod-….grafana.net"` and `oncall_loki_user = "<number>"`.
4. `terraform -chdir=infra/environments/prod plan` (only the Lambda and its role policy change), then apply.
5. Send the test alert above; the reply should show `App error logs (15 min): …`.

(This needs pod logs in Loki first, see section 11.)

## 5-7. AWS metrics and logs for the database and cluster

- **RDS metrics:** AWS console → RDS → Databases → `collab-editor-prod` → **Monitoring** (CPU, `DatabaseConnections`, `FreeableMemory`, credit balance).
- **PostgreSQL log:** CloudWatch → Log groups → `/aws/rds/instance/collab-editor-prod/postgresql` (7 days), or
  ```sh
  aws logs tail /aws/rds/instance/collab-editor-prod/postgresql --since 1h --profile collab --region ap-southeast-2
  ```
  If it has no streams, check the instance's log export setting. Slow statements (> 250 ms) appear here as `duration: … ms` once the #190 parameter group is applied (`_docs/deploy.md` "Database parameters", owner step). `pg_stat_statements` ranks statements by total time.
- **EKS log group:** `/aws/eks/collab-editor-prod/cluster` (7 days).

## 8-10. App logs: requests, sync_stats, jobs

The Go server writes **one JSON line per event** to stdout. Useful messages (`msg` field):

| `msg` | Meaning |
|---|---|
| `http request` | one finished request or WebSocket session: `method`, `route`, `status`, `duration_ms`, `request_id`, `trace_id`, `span_id` (if traced), `user_id` (if signed in) |
| `sync_stats` | every 15 s (`SYNC_STATS_INTERVAL`) per pod, see table below |
| `job failed; retrying`, `job dead` | background job problems |
| `sync: join too slow, dropped` | a client too slow to receive a document |
| `sync fanout: …` | cross-pod sync warnings (listener lost, queue filling, rejected notification) |
| `rate limiter: database unavailable, attempt refused` | login/register refused because the DB is down |
| `trace export failed` | tracing on but cannot reach Tempo |
| `tracing enabled` | tracing switched on, with the ratio |

**`sync_stats` fields** (`backend/sync_stats.go`; no user IDs, document IDs or text):

| Field | Meaning |
|---|---|
| `open_sockets`, `joined_sockets` | WebSockets open / fully joined |
| `rooms` | documents with a live room on this pod |
| `joins_in_progress` | documents being opened right now |
| `queued_bytes` | data waiting for slow clients |
| `frames_in`, `frames_out` | frames since the last record (delta) |
| `pool_acquired`, `pool_idle`, `pool_max` | DB pool connections in use / idle / maximum |
| `pool_acquire_count`, `pool_empty_acquire_count`, `pool_acquire_wait` | how often a connection was taken, how often the pool was empty, total wait (ns) |
| `fanout_published`, `fanout_notifies`, `fanout_flush_errors`, `fanout_flush_max` | cross-pod messages sent, NOTIFY calls, failures, slowest flush |
| `fanout_received`, `fanout_dropped`, `fanout_rejected`, `fanout_reconnects`, `fanout_listening` | messages received, dropped, rejected (bad signature), listener reconnects, listener up |
| `fanout_queue_usage` | PostgreSQL NOTIFY queue fill (0-1); a warning is logged above 0.5 |
| `remote_rows`, `catch_ups`, `remote_overflows`, `remote_queued_bytes`, `role_checks` | rows from other pods, catch-ups from the DB, room queue overflows, bytes queued, role re-checks |

The fan-out fields matter only when `SYNC_FANOUT=postgres` (currently off).

**How to read them without Grafana** (needs `kubectl` access to the cluster):
```sh
kubectl -n collab-prod logs deploy/collab-editor --since=15m
kubectl -n collab-prod logs deploy/collab-editor --since=5m | grep '"msg":"sync_stats"'
kubectl -n collab-prod logs deploy/collab-editor --since=1h | grep '"msg":"job '
```

**With Grafana Cloud Loki** (Explore → Loki data source):
```logql
{namespace="collab-prod", container="app"} | json | level="ERROR"
{namespace="collab-prod", container="app"} | json | msg="http request" | status >= 500
{namespace="collab-prod", container="app"} |= "job "
last_over_time({namespace="collab-prod"} | json | msg="sync_stats" | unwrap joined_sockets | __error__="" [1m]) by (pod)
```
Replace `joined_sockets` with any field from the table to graph it.

**Job queue in the database:**
```sql
SELECT kind, state, count(*) FROM jobs GROUP BY 1, 2;
SELECT id, kind, attempts, last_error, finished_at FROM jobs WHERE state = 'dead' ORDER BY id DESC LIMIT 20;
```

## 11. Grafana Cloud: pod metrics, pod logs, dashboard

**Decision (2026-12-12):** Grafana Cloud Free instead of CloudWatch Container Insights ($0 vs about $52/month). One **Grafana Alloy** pod in namespace `monitoring` ships pod metrics (from the kubelet's cAdvisor every 60 s) and pod logs (namespaces `collab-prod`, `collab-dev`, `traefik`). [`deploy/k8s/alloy-values.yaml`]

**Dashboard:** `deploy/grafana/collab-editor-prod.json`, titled **"collab-editor prod: pods and database"**:
- Pods row: CPU usage (cores), memory working set, memory % of limit, CPU throttling, restarts (approx., 1h), OOM kills (1h).
- Node row: node CPU %, memory %, filesystem %.
- Database row (CloudWatch data source): `CPUUtilization`, `DatabaseConnections`, `FreeableMemory`.

Handy PromQL (Explore → Prometheus):
```promql
rate(container_cpu_usage_seconds_total{namespace="collab-prod"}[5m]) / (container_spec_cpu_quota / container_spec_cpu_period)
container_memory_working_set_bytes / container_spec_memory_limit_bytes
increase(container_oom_events_total[1h])
up{cluster="collab-editor-prod"}
```

**State: Not confirmed.** The repository does not record that the stack, Alloy and the dashboard are set up. Earlier work notes from 2026-12-12 list "#126 Grafana setup/helm/dashboard" and "#132 Loki token" as owner steps still open, and P-37 shows the Lambda has no Loki config. Check with `kubectl -n monitoring get pods` (an `alloy-…` pod should be Running).

**Owner steps to set it up** (full version: `_docs/alerts.md` "Grafana Cloud … Owner steps"):
1. Sign up at grafana.com (Free, no card), create a stack. Note the **Prometheus** remote-write URL + user and the **Loki** URL + user from the Cloud Portal tiles.
2. Access Policies → policy with `metrics:write` and `logs:write` for this stack → create a token.
3. Create the Kubernetes Secret (prod cluster context):
   ```sh
   kubectl create namespace monitoring
   read -rs GC_TOKEN
   kubectl -n monitoring create secret generic grafana-cloud \
     --from-literal=prom-url='<Prometheus URL>' --from-literal=prom-user='<Prometheus user>' \
     --from-literal=loki-url='<Loki URL>' --from-literal=loki-user='<Loki user>' \
     --from-file=token=<(printf %s "$GC_TOKEN")
   unset GC_TOKEN
   ```
4. `terraform -chdir=infra/environments/prod plan` must show no changes while `grafana-cloud.auto.tfvars` still holds `null`s.
5. Install Alloy with the two `helm` commands at the top of `deploy/k8s/alloy-values.yaml`.
6. Check: `kubectl -n monitoring get pods`; `kubectl -n monitoring logs deploy/alloy | grep -i error` (no 401/403); in Grafana Explore, `up{cluster="collab-editor-prod"}` is 1 and `{cluster="collab-editor-prod", namespace="collab-prod"}` shows logs.
7. Grafana → Connections → Data sources → Add **CloudWatch** → auth "Grafana Assume Role"; copy Grafana's AWS account ID and External ID from the box.
8. Put those two values into `infra/environments/prod/grafana-cloud.auto.tfvars` (not secrets), merge via PR, then plan (only the role `collab-editor-prod-grafana-cloudwatch` and its policy are created) and apply; put the role ARN (`terraform output grafana_cloudwatch_role_arn`) in the data source.
9. Dashboards → New → Import → upload `deploy/grafana/collab-editor-prod.json`, pick the Prometheus and CloudWatch data sources.

Free tier limits: 10k metric series (this setup ≈ 150), 50 GB logs/month (estimate ≈ 1 GB), 14 days retention, 3 users.

## 12. Traces (Grafana Cloud Tempo)

**What:** the app can send a trace for a sample of requests: one span per request (named after the route) and one child span per SQL query. Log lines carry `trace_id`, so a log in Loki leads to its trace. WebSocket sessions get a span only for the handshake. [`backend/tracing.go`, `_docs/alerts.md` "Traces"]

**State: off.** Nothing is sent until the owner steps are done. Recommended setting: app `TRACE_SAMPLE_RATIO=0.05` (1 in 20 requests), Traefik tracing **off** (#358 open).

**Owner steps** (short; full in `_docs/alerts.md` "Traces"):
1. Grafana Cloud → OpenTelemetry tile → note the OTLP endpoint (`https://otlp-gateway-prod-<zone>.grafana.net/otlp`) and instance ID; create a token with `traces:write` only.
2. Create Secret `otel-traces` (keys `endpoint`, `authorization`) in `collab-prod` (and `traefik` only for the short check).
3. PR: `tracing: {enabled: true}` in `deploy/helm/collab-editor/values-prod.yaml`; the Deploy workflow rolls it out.
4. Check: `kubectl -n collab-prod logs deploy/collab-editor | grep '"tracing enabled"'`; in Grafana Explore → Tempo, TraceQL `{resource.service.name="collab-editor"}`.
5. Optional: Loki data source → Derived fields → `TraceID`, regex `"trace_id":"(\w+)"`, link to Tempo.

## 13. Health check

`GET /healthz` answers **200** while the database answers, **503** otherwise. Kubernetes uses it for readiness, and the ALB checks it every 15 s through Traefik.
```sh
curl -i https://collabeditor.com/healthz
```

## 14. Load-test metrics

See [02-load-testing.md](02-load-testing.md). Where they are:
- Local runs: `docs/load-testing/results/<run>/` (`summary.txt`, `summary.json`, `samples.csv`, `timeline.svg`, `exit.txt`) and the summary table in `docs/load-testing/REPORT.md`.
- GitHub Actions: Actions → "Load test (manual, in-runner stack)" → a run → Artifacts `loadtest-<tier>-shard-<n>` (14 days). **None exist yet.**
- To send k6 metrics live to Grafana: `K6_OUT=experimental-prometheus-rw` with `K6_PROMETHEUS_RW_SERVER_URL` (described, never used in a recorded run).

## 15. CI/CD results

GitHub → **Actions** tab. Workflows: CI, Quality, Contract, E2E, Deploy, Helm, Oncall, PgBouncer, AI evals, Load test. The Deploy run shows dev and prod deploy steps, the image scan and the smoke test; production waits for a reviewer's approval. The running version:
```sh
kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.template.spec.containers[0].image}'
```

## 16-17. Cost signals

- **AWS budget alert:** `infra/bootstrap/main.tf` creates an AWS Budget that e-mails `budget_alert_email`. AWS console → Billing → Budgets.
- **AI agent FinOps dashboard:** a local tool that reads Claude Code and Codex session logs and shows token cost per issue. How to run: `_docs/finops-dashboard.md`.

## Pending on your side (summary)

| What | Why it matters | Where the steps are |
|---|---|---|
| Grafana Cloud stack + Alloy + dashboard (#126) | pod CPU/memory, pod logs in Loki, the Grafana dashboard | section 11; `_docs/alerts.md` |
| CloudWatch role for Grafana (tfvars + apply) | DB panels in Grafana | section 11 steps 7-8 |
| Loki read token in SSM + `oncall_loki_url/user` + apply (#132, P-37) | app error counts in Telegram diagnoses | section 4 |
| Tracing Secret + values flag (#117) | traces in Tempo | section 12 |
| #190 RDS parameter group apply | slow-query log | `_docs/deploy.md` "Database parameters" |
| Decide on the 5xx alert latency (P-36, #369) | outages page in 70-89 s; errors of single routes still take 4-5 min, target was 2 | `_docs/problems.md` |

**Not confirmed from the repository:** whether the RED dashboard Terraform (`aws_cloudwatch_dashboard.red`) and the Grafana steps were applied. The repo describes them but does not record the live state.
