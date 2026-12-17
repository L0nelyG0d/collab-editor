# Production alerts to Telegram and the AI On-Call Responder

Course §2.4 (outage and SLO phone alerts, AI On-Call Responder) and §3.5 (SLO alert rules wired to the phone channel). Issues #70 (alerts) and #71 (responder). Terraform: `infra/environments/prod/alerts.tf` and `canary.tf` (#369). Lambdas: `infra/lambda/oncall/`, `infra/lambda/canary/`. CI: `.github/workflows/oncall.yml`.

## How it works

```
users ─▶ ALB (aws_lb.main) ─▶ Traefik ─▶ prod pods
           │ metrics every minute
           ▼
   CloudWatch alarms ──ALARM / OK──▶ SNS topic collab-editor-prod-alerts
                                         │
                                         ▼
                              Lambda collab-editor-prod-oncall
                              (reads bot token, chat id, optional Gemini
                               key from Secrets Manager collab-editor-prod/oncall)
                                 │ 1. page          │ 2. read-only evidence
                                 ▼                  ▼
                     Telegram group        CloudWatch GetMetricData (ALB, 15 min)
                     "collab-editor        GitHub API: production deploys, their diff, commits
                      alerts"  ◀── 3. diagnosis as a reply   Gemini: short AI summary (optional)
```

### Sync pod statistics

Each pod writes a `sync_stats` JSON record every 15 seconds (change with
`SYNC_STATS_INTERVAL`, a positive Go duration). The record contains only
aggregate socket, room, frame, queued-byte and pgxpool counters; it never
contains user IDs, document IDs or document text. In Grafana Explore, select
the production pod log stream and use this LogQL query to graph joined sockets
per pod over the last minute:

```logql
last_over_time({namespace="collab-prod"} | json | msg="sync_stats" | unwrap joined_sockets | __error__="" [1m]) by (pod)
```

Replace `joined_sockets` with `open_sockets`, `rooms`, `joins_in_progress`,
`queued_bytes`, `frames_in`, `frames_out`, `pool_acquired`, `pool_idle`,
`pool_max`, `pool_acquire_count`, `pool_empty_acquire_count` or
`pool_acquire_wait` to inspect another field. `pool_acquire_wait` is the cumulative time in
nanoseconds spent waiting for a connection when the pool was empty. Frame counts are deltas since the previous record;
other values are gauges or cumulative pool statistics.

- The alarms use the ALB's own metrics, so no application code or agent is needed. The exception is the canary (#369): EventBridge starts the Lambda `collab-editor-prod-canary` every minute; it probes `https://collabeditor.com/healthz` at 0, 15, 30 and 45 s and publishes each result at once as the high-resolution metric `CollabEditor/Canary` `ProbeSuccess` (1 = HTTP 200 with `{"status":"ok"}` within 7 s, 0 = anything else). Its alarms use the same SNS topic and on-call Lambda.
- Dev has no public Ingress (`values-dev.yaml`), so everything on the ALB is production traffic.
- Every alarm sends both **ALARM** (🔴) and **OK** (✅ recovered) messages. Right after the first `terraform apply` each alarm goes from "insufficient data" to OK once; that sends one ℹ️ "MONITORING OK" message per alarm, which is expected.
- The message is plain text: state change, reason with the datapoints, time (UTC), region and a link to the alarm in the AWS console.

## Alarms

| Alarm | Condition | Why this threshold |
|---|---|---|
| `collab-editor-prod-canary-down` | a failed probe of the public `/healthz` in each of two 30 s periods in a row; missing data keeps the state | The fast outage signal (#369). It sees what users see: DNS, TLS, ALB, Traefik, app and database. A gap under about 15 s, such as a pod replaced in 4 s, pages nobody; from 16 s it may page, and an outage of a minute or more always does. Two unrelated failed probes in adjacent periods also page: watch `ProbeSuccess` in the first week, and ask for 3 periods if that happens. |
| `collab-editor-prod-canary-silent` | no probe results for two 5-minute periods; the page may take 15–20 minutes, because CloudWatch first reuses older results | The canary itself stopped, so an outage would page only through `down`. Not an outage. |
| `collab-editor-prod-down` | target group `HealthyHostCount` < 1 for 1 minute; missing data counts as down | The ALB checks `/healthz` every 15 s through Traefik to the prod pods and marks a target unhealthy after 3 failures. No healthy target means every user gets 502/503. |
| `collab-editor-prod-5xx-rate` | (target 5xx + ALB 5xx) / requests > 5 % in 2 of 3 minutes, only minutes with ≥ 20 requests count | ALB 5xx (502/503/504) covers crashed or unreachable pods, target 5xx covers app errors. The request floor stops one failed request on a quiet night from paging. |
| `collab-editor-prod-latency-p95` | `TargetResponseTime` p95 > 1 s in 3 of 5 minutes | Latency SLO for API and page requests. For WebSockets the metric is the time to the `101` upgrade, so open editor sessions do not inflate it. |

Thresholds are Terraform variables (`alert_5xx_percent`, `alert_min_requests_per_minute`, `alert_latency_p95_seconds`).

**Time to the phone (target < 2 minutes).**

| Alarm | Measured | Expected |
|---|---|---|
| `canary-down` | **70 s** on 2026-12-17 (no pod, [drill 1B repeat](../docs/infra/chaos/drill-1b-repeat/README.md)) and **89 s** (database unreachable, [drill 3](../docs/infra/chaos/drill-3-database/README.md)) | about 1–1.5 minutes: up to 15 s to the next probe, the rest of two 30 s periods, then seconds for the evaluation, SNS, Lambda and Telegram; about 100 s at worst |
| `down` | 3 m 46 s on 2026-12-16, 3 m 32 s on 2026-12-17 | 3–4 minutes: CloudWatch evaluated the ALB's one-minute metric about 3 minutes late. It is the second, independent outage path |
| `5xx-rate` | 5 m 27 s on 2026-12-16 (AI errors), 3 m 54 s on 2026-12-17 (full outage) | 4–6 minutes: two bad minutes plus the same delay. The canary does not shorten this: errors of single routes leave `/healthz` at 200 |

Latency is a slower SLO signal by design (3 of 5 minutes). A full outage therefore pages twice: first `canary-down`, then `down`.

## Cost (AWS Free Plan)

| Item | Usage | Cost |
|---|---|---|
| CloudWatch alarms | 5 alarm metrics (the 5xx alarm's expression counts its 3 metrics) | free tier: 10 |
| Canary alarms (#369) | 1 high-resolution alarm and 1 standard alarm | about $0.30 a month for the first, paid from the Free Plan credits (the free tier covers standard alarms only); the second is in the free tier |
| Canary metric | 1 custom metric, about 173,000 `PutMetricData` calls a month | free tier: 10 metrics, 1 M requests |
| Canary Lambda | 43,200 runs a month of about 46 s at 128 MB, about 250,000 GB-s | free tier: 400,000 GB-s; shared with every other Lambda in the account |
| SNS | a few messages a day; Lambda deliveries | free tier: 1 M publishes |
| Lambda | a few invocations a day, 128 MB | free tier: 1 M requests |
| CloudWatch Logs | Lambda logs, 14-day retention | free tier: 5 GB |
| Secrets Manager | 1 secret | about $0.40 a month, paid from the Free Plan credits |
| CloudWatch GetMetricData | 6 metrics per alarm | $0.01 per 1,000 metrics: well under one cent a month |
| Gemini API | one short request per alarm | Google AI Studio free tier |

No resource here can upgrade the plan.

**RDS PostgreSQL logs (#141).** For the low-traffic t-class instance, budget 1–10 MB per day with the existing PostgreSQL logging settings. That is about 30–300 MB ingested per 30-day month and 7–70 MB retained at a steady rate over seven days, before CloudWatch compression. Both estimates fit within the respective 5 GB CloudWatch Logs free allowances if the account has room after other logs. Expect $0 in incremental ingestion and storage charges within those allowances. This is a sizing assumption. After deployment, check the log group's `IncomingBytes` against the estimate and review aggregate CloudWatch Logs use. [AWS CloudWatch pricing](https://aws.amazon.com/cloudwatch/pricing/#Free_tier)

## Owner steps (Damir or Yelkhan)

Nothing in AWS changes until these are done. Profile `collab`, region `ap-southeast-2`.

1. **Init.** `alerts.tf` uses the `hashicorp/archive` provider to zip the Lambda. Run `terraform -chdir=infra/environments/prod init`; it adds the provider to `.terraform.lock.hcl`. Commit the lock file change through an issue branch.
2. **Plan and approve.** `terraform -chdir=infra/environments/prod plan` must show only additions (11): the SNS topic and subscription, the secret (no version), the log group, the IAM role and policy, the Lambda and its permission, and 3 alarms. Nothing may change or be destroyed.
3. **Apply** after approval.
4. **Set the secret value** once. Create the file locally, never commit it, delete it afterwards:
   ```sh
   umask 077   # the file is readable only by you
   cat > /tmp/oncall-secret.json   # paste: {"telegram_bot_token": "<from @BotFather>", "telegram_chat_id": "<-100…>", "gemini_api_key": "<optional>"} then Ctrl-D
   aws secretsmanager put-secret-value --profile collab --region ap-southeast-2 \
     --secret-id collab-editor-prod/oncall --secret-string file:///tmp/oncall-secret.json
   rm /tmp/oncall-secret.json
   ```
   The chat id: add the bot to the alerts group, write any message there, open `https://api.telegram.org/bot<token>/getUpdates` in a private browser window (so the token is not kept in history) and take `"chat":{"id":…}` (negative for groups).
5. **Send a test alert** (it returns to OK by itself at the next evaluation, which also tests the recovery message):
   ```sh
   aws cloudwatch set-alarm-state --profile collab --region ap-southeast-2 \
     --alarm-name collab-editor-prod-5xx-rate --state-value ALARM --state-reason "Test alert"
   ```
   Expected: 🔴 in the group within seconds, a 🩺 diagnosis reply a few seconds later, ✅ about a minute later. If nothing arrives, check the Lambda logs: `aws logs tail /aws/lambda/collab-editor-prod-oncall --profile collab --region ap-southeast-2 --since 10m`.

## Runbook

The short first steps per alarm. The full runbooks for the top 5 failure modes, the real postmortem and the Chaos Game Day drill plan are in `docs/infra/` (#344): [RUNBOOKS.md](../docs/infra/RUNBOOKS.md), [postmortem-01.md](../docs/infra/postmortem-01.md), [chaos-game-day.md](../docs/infra/chaos-game-day.md).

**🔴 prod down (`canary-down` or `down`)**
1. Open the app URL and `/healthz`. 503 from `/healthz` means the app cannot reach the database; 502/504 means no pod answers.
2. `kubectl -n collab-prod get pods` and `kubectl -n collab-prod describe pod …`: CrashLoopBackOff, OOMKilled, image pull errors.
3. Recent deploy? Check the last Deploy run in GitHub Actions. If it started the problem, roll back: `helm -n collab-prod rollback collab-editor`.
4. Database: RDS status in the console; `/healthz` returns 503 while the database is unreachable.

**🔴 5xx rate**
1. ALB 5xx (502/503/504) vs target 5xx: in the alarm, open the metrics. ALB 5xx alone points at pods restarting or the ingress; target 5xx points at the app.
2. App logs: `kubectl -n collab-prod logs deploy/collab-editor --since=15m`.
3. If it began with a deploy, roll back as above.

**🔴 latency p95**
1. Pod CPU and memory: `kubectl -n collab-prod top pods`; the single t3.small node may be saturated.
2. RDS CPU and connections in the console.
3. A load test running against prod explains it; stop it or raise the threshold only for the test window.

**RDS PostgreSQL errors**

After the approved deployment, open CloudWatch → Log groups → `/aws/rds/instance/collab-editor-prod/postgresql` in `ap-southeast-2` to inspect PostgreSQL errors, failed connections, and deadlocks. The log group retains seven days. An operator with read access can tail the last hour:

```sh
aws logs tail /aws/rds/instance/collab-editor-prod/postgresql --since 1h --profile collab --region ap-southeast-2
```

For a different instance identifier, substitute it in the log group path. If the group has no streams, check the instance's PostgreSQL log export setting in the RDS console. [AWS RDS PostgreSQL log files](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_LogAccess.Concepts.PostgreSQL.html)

Slow-query logging (#190): once the owner has applied the parameter group (`_docs/deploy.md`, "Database parameters"), statements slower than 250 ms appear in the same log group as `duration: … ms  execute <unnamed>: …` without parameter values; `pg_stat_statements` ranks the statements by total time.

**Background job failing or dead (#193)**

There is no separate alarm: a job that fails logs `job failed; retrying` at warn level, and one that used up its attempts logs `job dead` at error level with its kind, id and last error, so it counts in the responder's app error logs (below). Grafana Explore → Loki: `{namespace="collab-prod", container="app"} |= "job "`. In the database: `SELECT id, kind, attempts, last_error, finished_at FROM jobs WHERE state = 'dead' ORDER BY id DESC LIMIT 20;`. Fix the cause, then queue it again: `UPDATE jobs SET state = 'queued', attempts = 0, run_at = now(), finished_at = NULL WHERE id = ...;`. A purge job that is dead is harmless for an hour: the next hour enqueues its own (README, "Background jobs").

**Canary (#369)**
`canary-down` alone, with `down` still OK several minutes later, points in front of the pods: DNS, the certificate, the HTTPS listener or routing. Its probes: `aws logs tail /aws/lambda/collab-editor-prod-canary --profile collab --region ap-southeast-2 --since 10m` (a line per failed probe, with the HTTP status or error type). To stop it: `aws events disable-rule --name collab-editor-prod-canary --profile collab --region ap-southeast-2`; `canary-down` then keeps its last state, and `canary-silent` pages after about 15 to 20 minutes.

On the first apply `canary-silent` may page 🔴 once, because there are no results yet; ✅ follows when the first ones arrive. To remove the canary: `terraform destroy` with `-target` on the resources of `canary.tf` only, with the owner's approval.

**Alert did not arrive**
Lambda logs (command above). `cannot read secret …` means step 4 was not done; `does not look like a bot token` means a typo or a space in the pasted token; `Telegram HTTP 400: chat not found` means a wrong chat id or the bot is not in the group; `Telegram HTTP 401` means a wrong token.

## Security

- The token and chat id exist only in Secrets Manager; Terraform creates the secret without a value, so they are not in git or the Terraform state.
- The Lambda role can write only its own log group, read only this secret and the one Loki token parameter, and read metrics; it cannot change anything in AWS. GitHub is read without credentials.
- The Lambda never logs the token; error messages carry the Telegram description or the error type, never the request URL. The token's format is checked when the secret is read, so a pasted space cannot end up in a URL error.

## Known limits

- The GitHub API is read without a token (60 requests an hour per address, shared with other Lambda users). When it refuses, the packet says "Unavailable: deploys: GitHub HTTP 403" and the metrics part still works.
- A page that still fails after Lambda's 2 automatic retries (secret not set, Telegram down) is only visible in the Lambda logs. A dead-letter queue with an e-mail subscription would make it visible; not added to stay small.
- The 5xx alarm needs the second bad minute plus the ALB metric delay: 5 m 27 s in the drill of 2026-12-16, over the 2-minute target (#369).
- The canary reports the site as up when any one load balancer address answers, so a failure of a single address is not seen.

## AI On-Call Responder

The Lambda attempts every page in the invocation before starting any diagnosis. For each successfully sent 🔴 ALARM page, it replies with a diagnostic packet if at least 85 s of the 120 s timeout are left. ✅ recoveries get no diagnosis. A diagnosis or reply failure does not trigger a retry. If any page failed, the invocation fails at the end so Lambda can retry delivery.

**Evidence (all read-only):**
- ALB metrics of the last 15 minutes from CloudWatch: requests, target 5xx, ALB 5xx, p95 latency, healthy and unhealthy targets. IAM allows only `cloudwatch:GetMetricData`.
- The public GitHub repository, unauthenticated:
  - **production deploys** from the GitHub deployments of the `production` environment, which the `deploy-prod` job creates. Only deployments whose job really started count (a run still waiting for approval, rejected, skipped or cancelled does not), and the start time is when the job actually began, not when the workflow run was created;
  - the **diff of the suspected (or newest) production deploy** against the deploy before it (`compare` API), or the newest commit's files when no production deploy exists yet;
  - the 5 newest commits on `main`.
- **App error logs** of the prod pods from Grafana Cloud Loki (#118, see "App log evidence" below): counts of error-level records by route and status and up to 3 trace IDs, never raw log lines.

**Diagnosis:**
- Deterministic rules (`diagnose.py`), chosen by alarm type first: down → pods down or `/healthz` failing; latency → slow responses (even with a stray 5xx); 5xx → application errors (target 5xx) or pods restarting or unreachable (ALB 5xx only). A production deploy that started up to 30 minutes before the alarm is named as the suspect, with the rollback command `helm -n collab-prod rollback collab-editor`. If that deploy itself failed, there is no rollback advice: `deploy-eks.sh` runs helm with `--rollback-on-failure`, so the previous release is probably back already, and the packet points to `helm -n collab-prod history collab-editor` instead.
- If the secret has `gemini_api_key`, Gemini (`gemini-flash-latest` by default, variable `oncall_gemini_model`) adds a short AI summary: suspected root cause, affected component, whether the deploy is likely, one next action. It gets only the alarm, the rule findings and the evidence above, never tokens or user data. Any Gemini error or quota limit just leaves the rule-based packet.
- The affected endpoint is per component, not per route: per-route data needs ALB access logs, which are not enabled.

Example reply:

```
🩺 Diagnosis (read-only)
AI summary:
Deploy a1b2c3d (Limit documents per user) started 13 minutes before the 5xx spike and changed backend/documents.go; it is the likely cause. Roll back.

Suspected cause: The application returns 5xx (30 of 400 requests in 15 min).
Affected: API routes behind the ALB (per-route data needs ALB access logs)
Last 15 min: requests 400, target 5xx 30, ALB 5xx 1, p95 max 0.42s, healthy min 1
Last production deploy: a1b2c3d success, started 2026-12-10T20:02:00Z
Newest commit on main: a1b2c3d Limit documents per user (Ali)
Changed in deploy 0f0f0f0..a1b2c3d: backend/documents.go (+40 -3)
Next steps:
• production deploy a1b2c3d started at 2026-12-10T20:02:00Z, shortly before the alarm: if it is the cause, roll back with `helm -n collab-prod rollback collab-editor`
• kubectl -n collab-prod logs deploy/collab-editor --since=15m
```

**Gemini key (optional).** Create a key in Google AI Studio (free tier is enough for a few alerts a day) and add it to the same secret as `"gemini_api_key"`. Without it the responder still sends the rule-based packet. To switch the diagnosis off: Lambda environment `DIAGNOSIS=off`.

**Tests.** `python -m unittest discover -s infra/lambda/oncall/tests` (CI: Oncall workflow). The golden cases in `test_responder.py` pin the deterministic diagnosis for each failure type, so a change to the rules shows up as a failing case.

## Grafana Cloud: pod metrics, pod logs, USE dashboard (#116, #118)

**Decision (user, 2026-12-12, "Switch to Grafana"):** Grafana Cloud Free instead of CloudWatch Container Insights (about $52 a month at US East rates against $0). One Grafana Alloy pod ships both pod metrics (#116) and pod logs (#118), so logs are shipped once. Tracing (#117) does not go through Alloy: the app and Traefik send OTLP straight to Tempo (section "Traces" below). The on-call responder's bounded log query (#118) follows separately.

**What is in the repo**
- `deploy/k8s/alloy-values.yaml`: chart `grafana/alloy` 1.16.1 (latest on Artifact Hub, read 2026-12-12) as **one Deployment pod** in namespace `monitoring`, no DaemonSet, no kube-state-metrics, no node-exporter, no config reloader. Installed with Helm like Traefik (no Helm or Kubernetes provider in Terraform: the prod root creates the cluster, and a provider configured from a cluster made in the same apply is fragile).
  - Metrics: the kubelet's cAdvisor endpoint of each node, scraped directly at `https://<node InternalIP>:10250/metrics/cadvisor` with the pod's service-account token (needs only `get` on `nodes/metrics`; the API server proxy path would need `nodes/proxy`, which it does not), every 60 s, filtered by an allowlist: container CPU, memory working set, memory limit, CPU quota/period (limit), CPU throttling (`container_cpu_cfs_*`), OOM events, container start time, filesystem usage, node CPU cores and memory. Only containers in `collab-prod`, `collab-dev`, `traefik`, `kube-system`, `monitoring` plus the node itself.
  - Logs: stdout/stderr of pods in `collab-prod`, `collab-dev`, `traefik`, read from the Kubernetes API (no host paths), labels `cluster`, `namespace`, `pod`, `container`, `app`.
  - RBAC (#129): the values file replaces the chart's default ClusterRole (which can read every Secret and ConfigMap) with only `get/list/watch` on `pods`, `pods/log`, `nodes` and `get` on `nodes/metrics`. The Grafana Cloud token reaches the pod through `secretKeyRef` env vars set by the kubelet, so Alloy needs no `secrets` permission. Check after install: `kubectl auth can-i list secrets --as=system:serviceaccount:monitoring:alloy` answers `no`.
- `deploy/grafana/collab-editor-prod.json`: **one Grafana dashboard with the pod and the DB panels** (#116 asks for both on the same dashboard; user decision 2026-12-12, "Move them to Grafana"). Pod rows: CPU cores, memory working set, memory % of limit, CPU throttling, restarts (approx.), OOM kills, node CPU/memory/filesystem %, all from series in the Alloy allowlist. DB row: RDS `CPUUtilization`, `DatabaseConnections`, `FreeableMemory` (Average, 5 min) through the CloudWatch data source. Data sources are template variables (`prom`, `cloudwatch`), picked on import; `cluster`, `namespace`, `db_instance` (`collab-editor-prod`) and `region` (`ap-southeast-2`) are plain variables. No account ID, ARN or token is in the file.
- `infra/environments/prod/observability.tf`: the IAM role `collab-editor-prod-grafana-cloudwatch` that Grafana Cloud assumes ("Grafana Assume Role"). Trust: only the Grafana Cloud AWS account in `var.grafana_cloud_aws_account_id`, only with `sts:ExternalId` = `var.grafana_cloud_external_id`. Both variables default to null and the role is created only when both are set, so CI validate needs nothing. Their values sit in the tracked, non-secret `infra/environments/prod/grafana-cloud.auto.tfvars` (null until the owner fills them), which Terraform loads automatically, so a plain plan or apply without `-var` flags never deletes the role (#130). The `.gitignore` excludes `*.tfvars` but makes an exception for this one file. Permissions: `cloudwatch:GetMetricData`, `cloudwatch:ListMetrics`, `ec2:DescribeRegions` (region list only), `Resource "*"` because these read actions support no resource scoping; no logs, alarms or any write action. This is a narrower subset of the metrics-only policy in Grafana's CloudWatch docs (which also lists alarm, EC2 tag/instance, `tag:GetResources` and Performance Insights reads that these 3 panels do not use). Output: `grafana_cloudwatch_role_arn`. The separate CloudWatch dashboard `collab-editor-prod-db` of the previous version is removed.
- Removed against the first version of this PR: the `amazon-cloudwatch-observability` addon, its 4 log groups, `CloudWatchAgentServerPolicy` on the node role (#128: no pod gets CloudWatch write rights any more) and the on-call role's Logs Insights grant.

**USE signals in Grafana (Explore or a dashboard, data source of the stack's Prometheus):**
- CPU % of limit: `rate(container_cpu_usage_seconds_total{namespace="collab-prod"}[5m]) / (container_spec_cpu_quota / container_spec_cpu_period)` (the app's limit is 1.5 cores in prod, #319; empty for containers without a CPU limit, such as Traefik: use usage in cores there)
- Memory % of limit: `container_memory_working_set_bytes / container_spec_memory_limit_bytes`
- Throttling: `rate(container_cpu_cfs_throttled_periods_total[5m]) / rate(container_cpu_cfs_periods_total[5m])`
- Errors: restarts as `changes(container_start_time_seconds{namespace="collab-prod"}[1h])` (approximate: there is no kube-state-metrics, to save a pod) and `increase(container_oom_events_total[1h])`
- Node saturation: `rate(container_cpu_usage_seconds_total{container=""}[5m]) / machine_cpu_cores`, `container_memory_working_set_bytes{container=""} / machine_memory_bytes`, `container_fs_usage_bytes{container=""} / container_fs_limit_bytes{container=""}`
- Not collected: CPU/memory **requests** % of node (that is kube-state-metrics data); `kubectl describe node` shows them.
- DB: the DB row of the same dashboard (CloudWatch data source).
- All of the above are panels in `deploy/grafana/collab-editor-prod.json`.

**Pod capacity (#127).** The single `t3.small` node takes at most **11 pods** (no prefix delegation or `max_pods` override). #188 lifts this: with VPC CNI prefix delegation a node takes up to 110 pods, so memory (about 1.4 GiB allocatable per node) becomes the limit, and the Cluster Autoscaler adds nodes up to `node_max_size` (`_docs/deploy.md` "Node autoscaling"). The count below is the state before #188. Pods after this change: collab-prod 1, collab-dev 1, Traefik 1, CoreDNS 2, aws-node 1, kube-proxy 1, Alloy 1 = **8** (the Container Insights version had 10). A `maxSurge: 1` rollout of prod and dev at the same time needs 10; Traefik rolling at the same moment, 11. So there is room for both rollouts; the 11th slot is the last. Anything new (a Job, another add-on, a second replica) has to be counted against this. Alloy requests 50m CPU and 128Mi memory (limit 256Mi) of the node's 2 vCPU / 2 GiB.

**Traefik at 2 replicas (#187).** 9 pods steady. A Traefik rollout uses no surge pod (`maxSurge: 0`, one pod at a time), but the old pod keeps its slot while it drains (up to 35 s) and the new one is created at once, so for that time a Traefik rollout needs one slot more. The worst case is 11 with prod and dev rolling at the same time, and 12 if Traefik rolls then too: one pod stays `Pending` until the draining Traefik pod exits. So Traefik is not upgraded during an app rollout (`_docs/deploy.md`, section Traefik). Requests on the node (EKS add-on defaults for CoreDNS 2 x 100m / 70Mi, kube-proxy 100m, aws-node 25m; read the real ones with `kubectl describe node`): prod 100m / 128Mi, dev 50m / 96Mi, Traefik 2 x 100m / 256Mi, CoreDNS 200m / 140Mi, kube-proxy 100m, aws-node 25m, Alloy 50m / 128Mi = about **725m CPU / 1004Mi** (before: about 575m / 556Mi), plus 128Mi and 96Mi while prod and dev roll. A `t3.small` has about 1.93 vCPU and about 1.4 GiB allocatable (2 GiB less the EKS kube-reserved 376Mi for 11 pods and the 100Mi eviction threshold), so it fits without #188. The limits add up to more than the node (Traefik alone 2 x 768Mi): fine at today's traffic, but a 10K-socket run needs the nodes of #188. PgBouncer (#186, 2 pods per namespace) does not fit in the 2 free slots for both namespaces; it waits for #188's pods per node.

**Expected volume.** Metrics: about 9 containers × about 11 kept series each + about 15 node series + `up` ≈ **150 active series**; each rollout adds about 15 new series for the new pod name for a while. Even at 100 rollouts a month this stays far below 10k. Logs: about **1 GB a month** (a guess; nothing in the repo measures it; node and kubelet logs are no longer shipped), against 50 GB. Check the real numbers after a day in the stack's usage/billing page.

**State (2026-12-17, #381):** done: the stack (Sydney region), the Secret, Alloy and the dashboard import. Evidence: `docs/infra/observability/`. The steps stay here for a rebuild or a token rotation.

**Owner steps** — nothing changes in AWS or Grafana until these are done.
1. Create the stack: sign up at grafana.com (Free, no card) and create a Grafana Cloud stack. In the Cloud Portal, open the stack's **Prometheus** tile and note the remote write URL (ends in `/api/prom/push`) and the username (number); open the **Loki** tile and note its URL (ends in `/loki/api/v1/push`) and username.
2. Create one token: Cloud Portal → Access Policies → create a policy with scopes `metrics:write` and `logs:write` for this stack only, then add a token to it. Copy it once; do not paste it into a file, chat or issue.
3. Create the Kubernetes Secret on the MacBook (kube context of the prod cluster). Exact names: namespace `monitoring`, Secret `grafana-cloud`, keys `prom-url`, `prom-user`, `loki-url`, `loki-user`, `token`. The token is read without echo so it stays out of shell history:
   ```
   kubectl create namespace monitoring
   read -rs GC_TOKEN
   kubectl -n monitoring create secret generic grafana-cloud \
     --from-literal=prom-url='<Prometheus URL>' --from-literal=prom-user='<Prometheus user>' \
     --from-literal=loki-url='<Loki URL>' --from-literal=loki-user='<Loki user>' \
     --from-file=token=<(printf %s "$GC_TOKEN")
   unset GC_TOKEN
   ```
4. Terraform (profile `collab`, region `ap-southeast-2`): `terraform -chdir=infra/environments/prod init` (a fresh checkout needs the `-backend-config` at the top of `backend.tf`), then `terraform -chdir=infra/environments/prod plan`. While `grafana-cloud.auto.tfvars` still holds the two `null`s it must show **no changes** (if the previous version of this PR was applied: destroy `aws_cloudwatch_dashboard.db`; if the earlier Container Insights version was applied: the addon, 4 log groups, the policy attachment and the on-call policy change being removed; all expected). The role comes in step 8.
5. Install Alloy: the two `helm` commands at the top of `deploy/k8s/alloy-values.yaml`.
6. Check: `kubectl -n monitoring get pods` shows one `alloy-…` pod Running; `kubectl -n monitoring logs deploy/alloy | grep -i error` shows no 401/403; `kubectl describe node` shows `Non-terminated Pods: (8 in total)` against `pods: 11` in Allocatable, and the CPU/memory requests. In Grafana, Explore → Prometheus: `up{cluster="collab-editor-prod"}` is 1; Explore → Loki: `{cluster="collab-editor-prod", namespace="collab-prod"}` shows pod logs.
7. **CloudWatch data source in Grafana Cloud** (needs the stack from step 1): Connections → Data sources → Add → **CloudWatch**. On its Settings tab, Authentication provider **Grafana Assume Role**; the instructions box there shows Grafana's AWS account ID and the **External ID** of this stack. Copy both (Grafana's docs give neither value; the trust policy in [AWS authentication](https://grafana.com/docs/grafana/latest/datasources/aws-cloudwatch/aws-authentication/), read 2026-12-12, is `sts:AssumeRole` from Grafana's AWS account with the condition `sts:ExternalId` = the stack's External ID, both taken from that box). The permissions follow the metrics-only policy in [Configure the CloudWatch data source](https://grafana.com/docs/grafana/latest/datasources/aws-cloudwatch/configure/), read the same day. Default region `ap-southeast-2`. Leave the page open.
8. **Role:** in `infra/environments/prod/grafana-cloud.auto.tfvars`, replace the two `null`s with the account ID and the External ID from the box (quoted strings), and commit the file through a PR (neither value is a secret; AWS treats the External ID as not secret). Then `terraform -chdir=infra/environments/prod plan`, with no `-var` flags. It must show only: create `aws_iam_role.grafana_cloudwatch[0]` and `aws_iam_role_policy.grafana_cloudwatch[0]` (plus the removals of step 4, if any). Apply after approval, then `terraform -chdir=infra/environments/prod output grafana_cloudwatch_role_arn`. Every later plan and apply reads the same file automatically, so the role stays; if a plan ever shows it being destroyed, stop and check that file. Back in the data source: paste the ARN into **Assume Role ARN**, Save & test.
9. **Dashboard:** Dashboards → New → Import → upload `deploy/grafana/collab-editor-prod.json`, then choose the stack's Prometheus data source in the `Prometheus` dropdown and the CloudWatch data source from step 7 in the `CloudWatch` dropdown at the top. All pod and DB panels should show data within a few minutes.
10. To rotate the token: create a new one, `kubectl -n monitoring delete secret grafana-cloud`, repeat step 3, `kubectl -n monitoring rollout restart deploy/alloy`, then delete the old token in the portal.

**Cost: Grafana Cloud Free limits** (source: [grafana.com/pricing](https://grafana.com/pricing/), read 2026-12-12)

| Item | Free tier, as the page states it | This setup |
|---|---|---|
| Price | "Always $0", "No charges ever", "No credit card required" | $0 |
| Metrics | "Limited to 10k active series per month", 14 days retention | ≈ 150 series |
| Logs | "Limited to 50 GB ingested per month", 14 day retention | ≈ 1 GB |
| Users | "Limited to 3 active users per month" | team fits |
| Kubernetes Monitoring app | 2,232 host hours and 37,944 container hours a month | not used (plain Alloy) |
| AWS side | not a Grafana charge | Alloy's share of the existing node; data out to the internet from the node may add a little AWS data transfer (about 1–2 GB a month) |
| DB panels in Grafana | CloudWatch `GetMetricData`, billed per metric requested (see below) | a few cents a month at most |

**CloudWatch API cost of the DB panels.** Each time the dashboard loads or refreshes, Grafana calls `GetMetricData` for the 3 RDS metrics, and AWS bills `GetMetricData` per metric requested; the [CloudWatch pricing page](https://aws.amazon.com/cloudwatch/pricing/) lists the unit price ($0.01 per 1,000 metrics requested, the same figure used for the on-call responder above) and states that `GetMetricData` is not part of the free API request allowance. So one dashboard load costs 3 metrics, and 1,000 loads (or 5-minute auto-refreshes of an open tab over about 3.5 days) cost about $0.03. `ListMetrics` (used while editing queries) is inside the free 1 million API requests. Closing the tab stops the calls; there is no CloudWatch dashboard any more.

**Known risk: kubelet serving certificate (x509).** The cAdvisor scrape (previous commit) verifies the kubelet at `https://<node IP>:10250` against the cluster CA (`ca.crt` of the service account). That only works if the kubelet's serving certificate is signed by the cluster CA. The node group sets no `ami_type`, and with Kubernetes 1.37 EKS uses Amazon Linux 2023, whose `nodeadm` kubelet defaults set `serverTLSBootstrap: true` and the `RotateKubeletServerCertificate` feature gate ([amazon-eks-ami, `nodeadm/internal/kubelet/config.go`](https://github.com/awslabs/amazon-eks-ami/blob/main/nodeadm/internal/kubelet/config.go), read 2026-12-12). So the kubelet asks for its serving certificate with a CSR (signer `kubernetes.io/kubelet-serving`), and once that CSR is approved the certificate is signed by the cluster CA and the scrape works. If the CSR is not approved, the kubelet serves a self-signed certificate and the scrape fails. The EKS [certificate signing page](https://docs.aws.amazon.com/eks/latest/userguide/cert-signing.html) (read 2026-12-12) does not describe kubelet serving CSRs, so check it on the cluster instead of assuming:
- Symptom: `up{cluster="collab-editor-prod"}` is 0 or missing and `kubectl -n monitoring logs deploy/alloy` shows `x509: certificate signed by unknown authority` (or `certificate is valid for …, not <IP>`).
- Check: `kubectl get csr` — kubelet-serving CSRs of the node should be `Approved,Issued`.
- If they are `Pending`: approve them with `kubectl certificate approve <name>` after checking that the requestor is `system:node:<node name>` and the IPs/DNS names are the node's; the kubelet renews the certificate, so a new CSR appears at each rotation and a node replacement, and this has to be repeated (or an approver installed, which costs a pod against the 11-pod limit, #127).
- Last resort, needs a separate decision: `insecure_skip_verify = true` in the `tls_config` of `prometheus.scrape "cadvisor"`. The bearer token still authenticates Alloy, but Alloy no longer verifies that it is talking to the kubelet.

**If the limits are exceeded:** the pricing page does not say, and Grafana's usage-limits documentation page (read the same day) does not state the Free tier behaviour for series or log volume either. With no card on file there is no bill; expect writes over the limit to be refused or throttled by Grafana Cloud, which shows as gaps in metrics or logs and errors in `kubectl -n monitoring logs deploy/alloy`. The fixes are on our side: narrow the allowlist or the log namespaces in `deploy/k8s/alloy-values.yaml`. Upgrading to a paid plan would need a separate decision.

## App log evidence (#118)

The responder reads the prod pods' structured JSON logs (#120) that Alloy ships to Grafana Cloud Loki (#126). It runs one LogQL query, `{namespace="collab-prod", container="app"} | json | level="ERROR"`, through Loki's `query_range` API:

- **Bounded:** the 15 minutes before the alarm minute plus one minute after, at most 200 records, one HTTP request with a 4 s total deadline; the token read from SSM has one attempt and a 2 s timeout.
- **Selected fields only:** from each record only `route` (the route pattern, e.g. `POST /api/documents`), `status` and `trace_id` are used, and only when they have the expected shape. The packet shows `App error logs (15 min): 5 error records; POST /api/documents 500 ×2, …` and `Trace IDs: …`; Gemini gets the same counts. Raw lines, error texts, user and request IDs never reach Telegram or Gemini. Use the trace IDs to open the full records in Grafana Explore.
- **Never blocks the page:** if the URL, user or parameter is not set, the token is missing or malformed, or the query fails or times out, the packet says `Logs unavailable: not configured` (or `token missing`, `Loki HTTP 401`, `timeout`, …) and everything else is sent as before.
- **Access:** a Grafana Cloud access-policy token with only the `logs:read` scope, stored in the SSM SecureString parameter `/collab-editor-prod/oncall/loki-read-token` (AWS-managed `aws/ssm` key). The Lambda role may only `ssm:GetParameter` that one parameter; it has no CloudWatch Logs read grants. Terraform does not create the parameter, so the token is not in git or the Terraform state.

**Owner steps (after the Grafana Cloud steps above, once pod logs show in Explore → Loki):**
1. Grafana Cloud portal → *Administration → Access policies* → *Create access policy*, realm: your stack, scope **`logs:read` only**; name it `collab-editor-oncall-read`. *Add token*, expiry e.g. 1 year, copy it once.
2. Store it (it never touches a file or the shell history):
   ```sh
   read -rs LOKI_TOKEN   # paste the token, Enter
   aws ssm put-parameter --profile collab --region ap-southeast-2 \
     --name /collab-editor-prod/oncall/loki-read-token --type SecureString --value "$LOKI_TOKEN"
   unset LOKI_TOKEN
   ```
   To rotate later, run it again with `--overwrite`.
3. Set the URL and user in the tracked `infra/environments/prod/grafana-cloud.auto.tfvars` (the values are not secrets; done 2026-12-17, #381): the same Loki URL and user as in Grafana Cloud step 1, the URL either as noted there or without its `/loki/api/v1/push` path:
   `oncall_loki_url = "https://logs-prod-….grafana.net"` and `oncall_loki_user = "123456"`.
4. `terraform -chdir=infra/environments/prod plan`: only the Lambda (3 new environment variables) and the role policy (statement `ReadLokiToken`) change in place. Apply after approval.
5. Test: send the test alert (Owner steps, step 5). The 🩺 reply shows an `App error logs (15 min)` line, or `Logs unavailable: …` with the reason (`Loki HTTP 401`: wrong user or token; `token unavailable (ParameterNotFound)`: step 2 not done; `not configured`: step 3 not applied).

## Traces (#117)

**Decision (owner, 2026-12-16):** the request to close every open issue, with Grafana Cloud Free chosen earlier for metrics and logs (#116, #118), is the approval of the Go OpenTelemetry packages and of the trace backend: OTLP/HTTP from the app and from Traefik straight to Grafana Cloud Tempo, with no collector pod (`_docs/questions.md` Q14). Tracing is **on in production** from the first deploy that includes #381, with the app at ratio `1` while traffic is a few users; dev and Traefik stay off.

**What a trace holds**
- Traefik (only while its flag is on, which until #358 is fixed is the owner's short check in step 5): one span per proxied request; it sends a W3C `traceparent` to the app. With Traefik's flag off (the default and the recommended setting) a trace starts at the app's server span.
- The app (`backend/tracing.go`): a server span per request named after the route (`GET /api/documents/{id}`), with `http.request.method`, `http.route` and `http.response.status_code`, a child of the incoming `traceparent`. `/healthz` gets none (probes every 10-15 s would fill the quota). The sync WebSocket gets one span for the handshake (auth, document check, upgrade), ended at the `101`; the session and its messages get none.
- PostgreSQL: one client span per query made inside a sampled request, named after the operation (`SELECT`, `INSERT`, `WITH`, ...), with `db.system.name`, `db.operation.name` and the statement text (`$n` placeholders, string literals replaced by `'?'`, at most 1 KiB). Arguments, error messages (only the SQLSTATE is kept), credentials, cookies and document content are never recorded. Queries outside a request (the hourly purge, sync writes on the room goroutine, the schema check at start) get no span.
- Logs: every request's JSON log lines carry the span's `trace_id` and `span_id`, so a log line in Loki leads to its trace in Tempo (and the on-call packet's trace IDs, #118, open in Tempo when the trace was sampled). With tracing off the lines keep `trace_id` (from `traceparent` or generated) and have no `span_id`.

**Sampling and bounds**
- `TRACE_SAMPLE_RATIO` (Helm `tracing.sampleRatio`, default `0.05`): the most the app keeps, as a share of requests, whatever a caller sends (#352). **Rule:** every request is kept by the app's own random draw at this ratio, never by the incoming trace ID or sampled flag; an incoming `sampled=false` is followed (it can only lower the volume); the incoming `tracestate` is dropped and `baggage` is never read. The trace ID and parent span ID of a valid `traceparent` are continued.
- Why not "trust `traceparent` only from Traefik": Traefik continues the client's own `traceparent` and `tracestate` and keeps any trace whose parent says sampled (its sampler is `ParentBased(TraceIDRatioBased)`, checked in the Traefik v3.8 source; #358). So a header that arrives from Traefik is still the client's, and every request reaches the app through Traefik anyway; a proxy check would add nothing. Before #352 the app decided by trace ID, so a client that picked a trace ID ending in `…0001` was always kept and its 8 KB `tracestate` was copied onto every span (QA measured 340-970x the expected bytes).
- **Recommended setting: the app at `0.05`, Traefik's tracing off.** 1 in 20 requests then gets a trace (API span → `SELECT`s), and nothing else is exported; the volume and cost below are for this setting. A client can opt its own requests out with `sampled=false` (their log lines stay).
- Why Traefik stays off (#358): Traefik v3.8 has no supported way to ignore a client's trace context. Its entry point extracts `traceparent`/`tracestate`/`baggage` with the global propagator before any middleware runs (`pkg/server/middleware/observability.go` `BuildEPChain`, then the router's middlewares, so a `headers` middleware that removes them comes too late); `entryPoints.*.forwardedHeaders.trustedIPs` covers only `X-Forwarded-*`, and every request arrives from the ALB anyway; `OTEL_PROPAGATORS=none` would stop the extraction but also stop Traefik sending `traceparent` to the app, so its span would no longer join the API trace; the ALB cannot remove request headers. With Traefik's tracing on, a client's sampled `traceparent` is always kept by Traefik (`ParentBased`) and its `tracestate` (up to about 8 KB) is copied onto Traefik's span, so Traefik's span volume is the client's to raise, not bounded by `sampleRate`. Traefik is turned on only for the short check in owner step 4.
- Once #358 is fixed: with Traefik's tracing on, every request carries Traefik's `traceparent`; the app drops what Traefik dropped (`sampled=false`) and keeps its ratio of the rest, so every API trace is whole (Traefik span → API span → `SELECT`s), but only Traefik's `sampleRate` × the app's ratio of requests have one, and Traefik exports a span of its own (about 0.4 KB) for `sampleRate` of all requests. For 1 in 20 whole traces that is Traefik `0.25` with the app at `0.2`, which also makes 4 in 5 of the kept traces Traefik-only; see the Traefik-on figures under the cost comparison.
- The batch processor holds at most 2048 spans and sends up to 512 per request every 5 s, gzip, 10 s timeout, retries for at most 30 s; when the queue is full new spans are dropped. Export failures are logged as one `trace export failed` line per minute with only a reason (`HTTP 401`, `timeout`, `connection failed`), never the endpoint, header or the collector's answer.

**Measured overhead** (2026-12-16, this branch on the build machine; `go test -run '^$' -bench 'BenchmarkRequestTracing|BenchmarkTraceQueue' -benchmem` in `backend/`, and the server binary run against local PostgreSQL with 3000 requests from 20 parallel clients):

| | main | tracing off | ratio 0.05 | ratio 1 | ratio 1, collector unreachable |
|---|---|---|---|---|---|
| Binary (stripped, as in the image) | 11.9 MB | 19.4 MB | | | |
| RSS idle | 11.8 MiB | 17.2 MiB | 16.9 MiB | 17.1 MiB | 17.1 MiB |
| RSS after the load (peak) | 17.3 MiB | 23.4 MiB | 22.8 MiB | 27.0 MiB | 26.8 MiB |
| Request path (benchmark, per request) | | 1.6 KB, 27 allocs | 2.8 KB, 50 allocs | 4.0 KB, 54 allocs | |

- Most of the fixed cost is the OTLP exporter's code (its protobuf package brings in gRPC), paid even with tracing off: about +7.5 MB of image and +5.5 MiB RSS. A full span queue holds about 1.4 MiB (`BenchmarkTraceQueueMemory`). Both fit the app's 128Mi request / 256Mi limit and `GOMEMLIMIT=200MiB` without a change; the pod count does not change (no collector).
- CPU: a few microseconds per request at ratio 0.05 (benchmark 5.6-8.5 µs off, 8.0-11.7 µs at 0.05, 7.9-13.1 µs at 1, on a shared machine with noisy timings); about 40 % more process CPU at ratio 1 on the trivial 401 route of the load run, no visible change at 0.05.

**Volume and cost** (recommended setting: app `0.05`, Traefik off). One kept `GET /api/documents` trace (server span plus its database spans) measured 1.6 KB of OTLP protobuf, about 110 bytes gzip on the wire. Per million requests: 1,000,000 × 0.05 = 50,000 traces × 1.6 KB = about 80 MB, against the 50 GB of traces a month of Grafana Cloud Free (the issue's [Grafana Free limits](https://grafana.com/get/); check the stack's usage page after a day). The app's ratio bounds this whatever a client sends (#352). AWS egress is 50,000 × 110 B = about 5.5 MB per million requests, well inside the 100 GB a month of free data transfer out. A load test at ratio 1 is the one way to use the quota quickly: keep the ratio low during load tests.

**Cost comparison: Grafana Cloud Free vs ADOT → X-Ray** (#117 criterion 2; Grafana Cloud was chosen, Q14). Planned rate: the REST peaks of the capacity plan (#176), 75 requests/s at the 10K tier and 750/s at the 100K tier, taken as if held all month (an upper bound): 75 × 2,592,000 s = 194.4 million and 1,944 million requests a month. At the recommended setting (app `0.05`, Traefik off) that is 1 in 20 requests traced, 1.6 KB per trace: 9.72 M traces × 1.6 KB = about 16 GB a month at the 10K tier, 97.2 M traces = about 156 GB at the 100K tier. WebSocket messages make no spans. Today's traffic (3 users) is far inside both free tiers.

| | Grafana Cloud Free (chosen) | AWS ADOT collector → X-Ray |
|---|---|---|
| Extra pod on the node | none (the app and Traefik send OTLP/HTTP directly) | one ADOT collector pod, about 50-100 MiB RSS, request about 50m / 128Mi like Alloy: the 10th of 11 pod slots, node requests about 1132Mi of about 1.4 GiB allocatable, so a rollout of prod, dev and Traefik together no longer fits; plus an IRSA role with `xray:PutTraceSegments` |
| App and Traefik memory | +5.5 MiB RSS fixed (exporter code), span queue at most about 1.4 MiB (measured above) | the same in the app (OTLP to the collector) |
| 10K tier: 9.72 M traces, about 16 GB a month | within the 50 GB: $0 | recorded $5.00 per million after the free 100,000: (9.72 − 0.1) × $5 = about $48; retrieved and scanned $0.50 per million after the free 1 million (say each trace read once): (9.72 − 1) × $0.50 = about $4; about **$52 a month** |
| 100K tier: 97.2 M traces, about 156 GB a month | 106 GB over the 50 GB: on Free, ingestion stops at the limit (traces lost, no bill); on a paid plan about $0.50 per GB: 106 × $0.50 = about $53 a month | (97.2 − 0.1) × $5 = about $486 recorded + (97.2 − 1) × $0.50 = about $48 retrieved/scanned: about **$534 a month** |
| CloudWatch | none | with X-Ray Transaction Search the spans are billed as CloudWatch Logs ingestion instead (about $0.50 per GB in us-east-1, more in ap-southeast-2) plus $0.03 per GB-month stored, beyond the 5 GB free logs ingestion: (16 − 5) × $0.50 + 16 × $0.03 = about $6 a month at the 10K tier, (156 − 5) × $0.50 + 156 × $0.03 = about $80 at the 100K tier |
| Egress | gzip OTLP to Grafana: 9.72 M × 110 B = about 1.1 GB a month at the 10K tier, about 11 GB at the 100K tier, inside the 100 GB free | none to X-Ray inside the region (public subnets, no NAT gateway) |

Grafana Cloud Free costs no node slot and stays at $0 up to about the 32K tier (50 GB ÷ 80 MB per million requests = 625 M requests a month = about 241 requests/s, 3.2 × the 10K tier's 75/s); ADOT/X-Ray is $0 only within 100,000 traces a month and needs a paid service past it, which the Free Plan rule (`_docs/rules.md`) does not allow without the owner's approval. The AWS prices are the published list prices as known on 2026-12-16 and were not re-read from the [AWS pricing](https://aws.amazon.com/cloudwatch/pricing/) page here (not reachable from the build machine): check them before relying on the AWS column.

**If Traefik's tracing were on** (not recommended until #358 is fixed; for planning once it is). Traefik exports its own span, about 0.4 KB (an estimate: about 2 KB for a whole trace minus the 1.6 KB measured for the app's part), for `sampleRate` of all requests, and each of them is a trace X-Ray records. At Traefik `0.25` with the app at `0.2` (1 in 20 whole traces), per million requests: 250,000 Traefik spans × 0.4 KB + 50,000 app traces × 1.6 KB = 100 + 80 = about 180 MB, and 250,000 traces recorded (1 in 4 requests). Grafana: about 35 GB a month at the 10K tier ($0), about 350 GB at the 100K tier (300 GB × $0.50 = about $150 on a paid plan), free up to about the 14K tier. X-Ray: 48.6 M traces at the 10K tier, (48.6 − 0.1) × $5 + (48.6 − 1) × $0.50 = about $266 a month; 486 M at the 100K tier, about $2,670 a month. While #358 is open these are lower bounds: a client that sends a sampled `traceparent` gets a Traefik span for every one of its requests, with its `tracestate` of up to about 8 KB, whatever `sampleRate` says.

**Owner steps** — nothing is sent until these are done; each step can be undone by setting the flag back to `false`.
1. **Endpoint and token.** Grafana Cloud portal → the stack → **OpenTelemetry** (OTLP) tile → *Configure*: note the OTLP endpoint (`https://otlp-gateway-prod-<zone>.grafana.net/otlp`) and the instance ID (a number). *Administration → Access policies* → create a policy for this stack with the scope **`traces:write` only**, name it `collab-editor-traces`, add a token and copy it once.
2. **Kubernetes Secret** `otel-traces` (keys `endpoint` and `authorization`) in `collab-prod` and `traefik` (and `collab-dev` if dev should trace too). The token is read without echo, so it is not in the shell history, a file or the process list:
   ```sh
   read -rs GC_TRACES_TOKEN   # paste the token, Enter
   GC_TRACES_AUTH="Basic $(printf '%s:%s' '<instance ID>' "$GC_TRACES_TOKEN" | base64 | tr -d '\n')"
   for ns in collab-prod traefik; do
     kubectl -n "$ns" create secret generic otel-traces \
       --from-literal=endpoint='https://otlp-gateway-prod-<zone>.grafana.net/otlp' \
       --from-file=authorization=<(printf %s "$GC_TRACES_AUTH")
   done
   unset GC_TRACES_TOKEN GC_TRACES_AUTH
   ```
   The token stays out of Secrets Manager and the runtime Secret on purpose: the Deploy workflow never reads it. To rotate, delete and create the Secret again, then `kubectl -n collab-prod rollout restart deploy/collab-editor` (and the same for `traefik`).
3. **App flag** (a pull request): in `deploy/helm/collab-editor/values-prod.yaml` add `tracing: {enabled: true}` (set `sampleRatio: "1"` for the check in step 5, then back to the recommended `"0.05"`, the default). The Deploy workflow rolls it out; without the Secret the new pod does not start and helm rolls back.
4. **Traefik flag, for the check only** (the same or another pull request): in `deploy/k8s/traefik-values.yaml` set `tracing.otlp.enabled: true` and add `sampleRate: 1` under `tracing`, with the app at `"1"` (step 3). After the check in step 5, set `enabled` back to `false` and remove `sampleRate` in a pull request the same day: until #358 is fixed a client can make Traefik export a span, with its own `tracestate`, for every one of its requests (see "Sampling and bounds"), so Traefik's tracing is not left on. `scripts/deploy-eks.sh` upgrades Traefik with that file on the next deploy (not during an app rollout, see "Pod capacity" above).
5. **Check.** `kubectl -n collab-prod logs deploy/collab-editor | grep '"tracing enabled"'` shows the ratio; no `trace export failed` lines (`HTTP 401`/`403`: wrong instance ID or token scope; `HTTP 404`: endpoint without `/otlp`). In Grafana, Explore → Loki: `{namespace="collab-prod", container="app"} | json | msg="http request" | span_id != ""`, take a `trace_id`, and open it in Explore → Tempo (with ratio `0.05` only 1 in 20 is there; TraceQL `{resource.service.name="collab-editor"}` lists the kept ones). While Traefik's flag is on, the trace shows the Traefik span, the app's server span under it and the `SELECT`/`INSERT` spans under that, all with one trace ID; afterwards (Traefik off, app `0.05`) a trace starts at the app's server span.
6. **Optional: link logs to traces.** Loki data source → *Derived fields* → name `TraceID`, regex `"trace_id":"(\w+)"`, internal link to the Tempo data source, query `${__value.raw}`.
