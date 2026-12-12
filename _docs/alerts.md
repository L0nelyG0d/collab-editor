# Production alerts to Telegram and the AI On-Call Responder

Course §2.4 (outage and SLO phone alerts, AI On-Call Responder) and §3.5 (SLO alert rules wired to the phone channel). Issues #70 (alerts) and #71 (responder). Terraform: `infra/environments/prod/alerts.tf`. Lambda: `infra/lambda/oncall/`. CI: `.github/workflows/oncall.yml`.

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

- The alarms use the ALB's own metrics, so no application code or agent is needed.
- Dev has no public Ingress (`values-dev.yaml`), so everything on the ALB is production traffic.
- Every alarm sends both **ALARM** (🔴) and **OK** (✅ recovered) messages. Right after the first `terraform apply` each alarm goes from "insufficient data" to OK once; that sends one ℹ️ "MONITORING OK" message per alarm, which is expected.
- The message is plain text: state change, reason with the datapoints, time (UTC), region and a link to the alarm in the AWS console.

## Alarms

| Alarm | Condition | Why this threshold |
|---|---|---|
| `collab-editor-prod-down` | target group `HealthyHostCount` < 1 for 1 minute; missing data counts as down | The ALB checks `/healthz` every 15 s through Traefik to the prod pods and marks a target unhealthy after 3 failures. No healthy target means every user gets 502/503. |
| `collab-editor-prod-5xx-rate` | (target 5xx + ALB 5xx) / requests > 5 % in 2 of 3 minutes, only minutes with ≥ 20 requests count | ALB 5xx (502/503/504) covers crashed or unreachable pods, target 5xx covers app errors. The request floor stops one failed request on a quiet night from paging. |
| `collab-editor-prod-latency-p95` | `TargetResponseTime` p95 > 1 s in 3 of 5 minutes | Latency SLO for API and page requests. For WebSockets the metric is the time to the `101` upgrade, so open editor sessions do not inflate it. |

Thresholds are Terraform variables (`alert_5xx_percent`, `alert_min_requests_per_minute`, `alert_latency_p95_seconds`).

**Time to the phone (target < 2 minutes).** Prod down: up to 45 s until the health check marks the target unhealthy, then the next 1-minute datapoint, then a few seconds through SNS, Lambda and Telegram: about 1.5–2 minutes. 5xx: the second bad minute, about 2 minutes. Latency is a slower SLO signal by design (3 of 5 minutes).

## Cost (AWS Free Plan)

| Item | Usage | Cost |
|---|---|---|
| CloudWatch alarms | 5 alarm metrics (the 5xx alarm's expression counts its 3 metrics) | free tier: 10 |
| SNS | a few messages a day; Lambda deliveries | free tier: 1 M publishes |
| Lambda | a few invocations a day, 128 MB | free tier: 1 M requests |
| CloudWatch Logs | Lambda logs, 14-day retention | free tier: 5 GB |
| Secrets Manager | 1 secret | about $0.40 a month, paid from the Free Plan credits |
| CloudWatch GetMetricData | 6 metrics per alarm | $0.01 per 1,000 metrics: well under one cent a month |
| Gemini API | one short request per alarm | Google AI Studio free tier |

No resource here can upgrade the plan.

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

**🔴 prod down**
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

**Alert did not arrive**
Lambda logs (command above). `cannot read secret …` means step 4 was not done; `does not look like a bot token` means a typo or a space in the pasted token; `Telegram HTTP 400: chat not found` means a wrong chat id or the bot is not in the group; `Telegram HTTP 401` means a wrong token.

## Security

- The token and chat id exist only in Secrets Manager; Terraform creates the secret without a value, so they are not in git or the Terraform state.
- The Lambda role can write only its own log group, read only this secret, and read metrics; it cannot change anything in AWS. GitHub is read without credentials.
- The Lambda never logs the token; error messages carry the Telegram description or the error type, never the request URL. The token's format is checked when the secret is read, so a pasted space cannot end up in a URL error.

## Known limits

- The GitHub API is read without a token (60 requests an hour per address, shared with other Lambda users). When it refuses, the packet says "Unavailable: deploys: GitHub HTTP 403" and the metrics part still works.
- A page that still fails after Lambda's 2 automatic retries (secret not set, Telegram down) is only visible in the Lambda logs. A dead-letter queue with an e-mail subscription would make it visible; not added to stay small.
- The 5xx alarm needs the second bad minute plus the ALB metric delay, so about 2 minutes; the failure drill (§3.6) measures the real time.

## AI On-Call Responder

The Lambda attempts every page in the invocation before starting any diagnosis. For each successfully sent 🔴 ALARM page, it replies with a diagnostic packet if at least 77 s of the 120 s timeout are left. ✅ recoveries get no diagnosis. A diagnosis or reply failure does not trigger a retry. If any page failed, the invocation fails at the end so Lambda can retry delivery.

**Evidence (all read-only):**
- ALB metrics of the last 15 minutes from CloudWatch: requests, target 5xx, ALB 5xx, p95 latency, healthy and unhealthy targets. IAM allows only `cloudwatch:GetMetricData`.
- The public GitHub repository, unauthenticated:
  - **production deploys** from the GitHub deployments of the `production` environment, which the `deploy-prod` job creates. Only deployments whose job really started count (a run still waiting for approval, rejected, skipped or cancelled does not), and the start time is when the job actually began, not when the workflow run was created;
  - the **diff of the suspected (or newest) production deploy** against the deploy before it (`compare` API), or the newest commit's files when no production deploy exists yet;
  - the 5 newest commits on `main`.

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

**Decision (user, 2026-12-12, "Switch to Grafana"):** Grafana Cloud Free instead of CloudWatch Container Insights (about $52 a month at US East rates against $0). One Grafana Alloy pod ships both pod metrics (#116) and pod logs (#118), so logs are shipped once. Tracing (#117) is not part of this. The on-call responder's bounded log query (#118) follows separately.

**What is in the repo**
- `deploy/k8s/alloy-values.yaml`: chart `grafana/alloy` 1.16.1 (latest on Artifact Hub, read 2026-12-12) as **one Deployment pod** in namespace `monitoring`, no DaemonSet, no kube-state-metrics, no node-exporter, no config reloader. Installed with Helm like Traefik (no Helm or Kubernetes provider in Terraform: the prod root creates the cluster, and a provider configured from a cluster made in the same apply is fragile).
  - Metrics: the kubelet's cAdvisor endpoint of each node, scraped directly at `https://<node InternalIP>:10250/metrics/cadvisor` with the pod's service-account token (needs only `nodes/metrics`, which chart 1.16.1's default ClusterRole grants; the API server proxy path would need `nodes/proxy`, which it does not), every 60 s, filtered by an allowlist: container CPU, memory working set, memory limit, CPU quota/period (limit), CPU throttling (`container_cpu_cfs_*`), OOM events, container start time, filesystem usage, node CPU cores and memory. Only containers in `collab-prod`, `collab-dev`, `traefik`, `kube-system`, `monitoring` plus the node itself.
  - Logs: stdout/stderr of pods in `collab-prod`, `collab-dev`, `traefik`, read from the Kubernetes API (no host paths), labels `cluster`, `namespace`, `pod`, `container`, `app`.
- `infra/environments/prod/observability.tf`: only the CloudWatch dashboard `collab-editor-prod-db` with RDS `CPUUtilization`, `DatabaseConnections`, `FreeableMemory` (RDS publishes these already). One dashboard, 3 metrics: inside CloudWatch's free 3 dashboards of up to 50 metrics each, and the only dashboard in this repo.
- Removed against the first version of this PR: the `amazon-cloudwatch-observability` addon, its 4 log groups, `CloudWatchAgentServerPolicy` on the node role (#128: no pod gets CloudWatch write rights any more) and the on-call role's Logs Insights grant.

**USE signals in Grafana (Explore or a dashboard, data source of the stack's Prometheus):**
- CPU % of limit: `rate(container_cpu_usage_seconds_total{namespace="collab-prod"}[5m]) / (container_spec_cpu_quota / container_spec_cpu_period)` (the app sets no CPU limit, so this is empty for it; use usage in cores instead)
- Memory % of limit: `container_memory_working_set_bytes / container_spec_memory_limit_bytes`
- Throttling: `rate(container_cpu_cfs_throttled_periods_total[5m]) / rate(container_cpu_cfs_periods_total[5m])`
- Errors: restarts as `changes(container_start_time_seconds{namespace="collab-prod"}[1h])` (approximate: there is no kube-state-metrics, to save a pod) and `increase(container_oom_events_total[1h])`
- Node saturation: `rate(container_cpu_usage_seconds_total{container=""}[5m]) / machine_cpu_cores`, `container_memory_working_set_bytes{container=""} / machine_memory_bytes`, `container_fs_usage_bytes{container=""} / container_fs_limit_bytes{container=""}`
- Not collected: CPU/memory **requests** % of node (that is kube-state-metrics data); `kubectl describe node` shows them.
- DB: CloudWatch dashboard `collab-editor-prod-db` (or add CloudWatch as a data source in Grafana later).

**Pod capacity (#127).** The single `t3.small` node takes at most **11 pods** (no prefix delegation or `max_pods` override). Pods after this change: collab-prod 1, collab-dev 1, Traefik 1, CoreDNS 2, aws-node 1, kube-proxy 1, Alloy 1 = **8** (the Container Insights version had 10). A `maxSurge: 1` rollout of prod and dev at the same time needs 10; Traefik rolling at the same moment, 11. So there is room for both rollouts; the 11th slot is the last. Anything new (a Job, another add-on, a second replica) has to be counted against this. Alloy requests 50m CPU and 128Mi memory (limit 256Mi) of the node's 2 vCPU / 2 GiB.

**Expected volume.** Metrics: about 9 containers × about 11 kept series each + about 15 node series + `up` ≈ **150 active series**; each rollout adds about 15 new series for the new pod name for a while. Even at 100 rollouts a month this stays far below 10k. Logs: about **1 GB a month** (a guess; nothing in the repo measures it; node and kubelet logs are no longer shipped), against 50 GB. Check the real numbers after a day in the stack's usage/billing page.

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
4. Terraform (profile `collab`, region `ap-southeast-2`): `terraform -chdir=infra/environments/prod init` (a fresh checkout needs the `-backend-config` at the top of `backend.tf`), then `terraform -chdir=infra/environments/prod plan`. It must show only: create `aws_cloudwatch_dashboard.db`. (If the earlier Container Insights version of this PR was ever applied, it also shows the addon, 4 log groups, the policy attachment and the on-call policy change being removed; that is expected.) Apply after approval: `terraform -chdir=infra/environments/prod apply`.
5. Install Alloy: the two `helm` commands at the top of `deploy/k8s/alloy-values.yaml`.
6. Check: `kubectl -n monitoring get pods` shows one `alloy-…` pod Running; `kubectl -n monitoring logs deploy/alloy | grep -i error` shows no 401/403; `kubectl describe node` shows `Non-terminated Pods: (8 in total)` against `pods: 11` in Allocatable, and the CPU/memory requests. In Grafana, Explore → Prometheus: `up{cluster="collab-editor-prod"}` is 1; Explore → Loki: `{cluster="collab-editor-prod", namespace="collab-prod"}` shows pod logs.
7. To rotate the token: create a new one, `kubectl -n monitoring delete secret grafana-cloud`, repeat step 3, `kubectl -n monitoring rollout restart deploy/alloy`, then delete the old token in the portal.

**Cost: Grafana Cloud Free limits** (source: [grafana.com/pricing](https://grafana.com/pricing/), read 2026-12-12)

| Item | Free tier, as the page states it | This setup |
|---|---|---|
| Price | "Always $0", "No charges ever", "No credit card required" | $0 |
| Metrics | "Limited to 10k active series per month", 14 days retention | ≈ 150 series |
| Logs | "Limited to 50 GB ingested per month", 14 day retention | ≈ 1 GB |
| Users | "Limited to 3 active users per month" | team fits |
| Kubernetes Monitoring app | 2,232 host hours and 37,944 container hours a month | not used (plain Alloy) |
| AWS side | not a Grafana charge | Alloy's share of the existing node; data out to the internet from the node may add a little AWS data transfer (about 1–2 GB a month) |
| DB dashboard | CloudWatch free allowance (3 dashboards, 50 metrics each) | $0 |

**If the limits are exceeded:** the pricing page does not say, and Grafana's usage-limits documentation page (read the same day) does not state the Free tier behaviour for series or log volume either. With no card on file there is no bill; expect writes over the limit to be refused or throttled by Grafana Cloud, which shows as gaps in metrics or logs and errors in `kubectl -n monitoring logs deploy/alloy`. The fixes are on our side: narrow the allowlist or the log namespaces in `deploy/k8s/alloy-values.yaml`. Upgrading to a paid plan would need a separate decision.
