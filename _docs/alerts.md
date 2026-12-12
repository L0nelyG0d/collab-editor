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

## Container Insights: pod metrics, pod logs, USE dashboard (#116, #118)

**Decision (user, 2026-12-12):** CloudWatch Container Insights for both pod metrics (#116) and pod logs (#118), shared, so logs are shipped once. Not metrics-server + kube-state-metrics + Grafana Cloud, not a separate Fluent Bit DaemonSet. Tracing (#117) is not part of this.

**What `infra/environments/prod/observability.tf` adds**
- The `amazon-cloudwatch-observability` EKS addon (CloudWatch agent + Fluent Bit) in **standard** mode (not enhanced), with Application Signals/traces off. Its pods use the node role, which gets `CloudWatchAgentServerPolicy`.
- Log groups created before the addon, each with an explicit retention: `/aws/containerinsights/collab-editor-prod/application` (pod stdout/stderr, 7 days), `.../performance` (metric records, 1 day; the metrics themselves stay), `.../dataplane` and `.../host` (kubelet/node logs the addon ships by default, 1 day).
- Dashboard `collab-editor-prod-use`: pod CPU and memory % of limit, pod CPU/memory requests % of node, container restarts, node CPU/memory/disk %, and RDS `CPUUtilization`, `DatabaseConnections`, `FreeableMemory` for the prod DB (RDS already publishes these; nothing is collected for them).
- The on-call Lambda role (`alerts.tf`) may run Logs Insights queries on the application group only (`logs:StartQuery` scoped to it, `logs:GetQueryResults`); no write or delete on any log group.

**Signals, checked against standard mode:** utilization and limits/requests, restarts and node saturation are exported. CPU throttling is not a standard-mode metric (enhanced mode adds it, billed per observation); memory pressure shows as memory % of limit near 100 plus restarts.

**Owner steps (on the MacBook, profile `collab`, region `ap-southeast-2`)** — nothing changes in AWS until these are done:
1. `terraform -chdir=infra/environments/prod init` (a fresh checkout needs the `-backend-config` shown at the top of `infra/environments/prod/backend.tf`)
2. `terraform -chdir=infra/environments/prod plan` must show only these changes: 4 log groups, 1 IAM policy attachment, the EKS addon, the dashboard, and an in-place update of the on-call IAM policy. If any log group above already exists (the addon was installed by hand), import it first instead of letting the plan fail: `terraform -chdir=infra/environments/prod import aws_cloudwatch_log_group.ci_application /aws/containerinsights/collab-editor-prod/application` (same for the others).
3. Apply after approval: `terraform -chdir=infra/environments/prod apply`.
4. Check: `kubectl -n amazon-cloudwatch get pods` shows the agent and Fluent Bit running; after ~10 minutes the dashboard shows pods, and `aws logs tail /aws/containerinsights/collab-editor-prod/application --profile collab --region ap-southeast-2 --since 10m` shows pod logs.

**Cost — monthly estimate (estimate only; the owner confirms with Cost Explorer after applying)**

Sources, read 2026-12-12: [AWS CloudWatch pricing](https://aws.amazon.com/cloudwatch/pricing/) and [Grafana Cloud Free](https://grafana.com/get/). Region: `ap-southeast-2` (Sydney), the only region `infra/environments/prod/variables.tf` allows. The AWS page, as read, shows only US East rates ("Pricing values displayed here are based on US East Regions"; "Pricing varies by Region"), so the dollar figures below use those rates; check the Sydney rates with the page's region selector before approval.

Assumptions from the repo: 1 cluster, 1 node (`aws_eks_node_group.main`: `t3.small`, desired/min/max 1, `infra/environments/prod/main.tf`). About 10 pods: collab-editor in `collab-prod` and `collab-dev` (1 replica each, `replicaCount: 1`, autoscaling off in `deploy/helm/collab-editor/values.yaml`), Traefik (1, `deploy/k8s/traefik-values.yaml`), EKS system pods (CoreDNS ×2, aws-node, kube-proxy) and the addon's own pods (CloudWatch agent, Fluent Bit, controller). About 5 services and 5 namespaces (`collab-prod`, `collab-dev`, `traefik`, `kube-system`, `amazon-cloudwatch`). Pod stdout plus node logs: about 1 GB a month (a guess; nothing in the repo measures it).

Container Insights, standard mode (counts and per-unit log sizes from the AWS page's EKS example):

| Item | Arithmetic | Monthly |
|---|---|---|
| Metrics: 24/cluster, 8/node, 9/pod, 6/service, 6/namespace | 24 + 8×1 + 9×10 + 6×5 + 6×5 = 182 metrics | |
| Metrics cost (free tier: 10 custom metrics; $0.30 per metric, first 10,000) | (182 − 10) × $0.30 | $51.60 |
| Performance log records (GB per cluster 0.01621, node 0.21365, pod 0.45845, service 0.02182, namespace 0.0185) | 0.01621 + 0.21365 + 10×0.45845 + 5×0.02182 + 5×0.0185 ≈ 5.02 GB | |
| Pod and node logs (assumption above) | ≈ 1 GB | |
| Log ingestion (free tier: 5 GB shared by ingestion, archive storage and Logs Insights scans; $0.50 per GB) | (5.02 + 1 − 5) × $0.50 ≈ 1.02 × $0.50 | ≈ $0.51 |
| Log storage ($0.03 per GB per month; 1–7 day retention keeps well under 1 GB stored) | < 1 GB × $0.03 | < $0.03 |
| Logs Insights scans (on-call queries on the ~1 GB application group) | no per-GB rate on the page as read | not priced here |
| Dashboard (free tier: 3 custom dashboards, up to 50 metrics each) and RDS metrics | free | $0 |
| **Total** | | **≈ $52 a month** (US East rates) |

Metrics are almost all of it, and they scale with pods: each extra pod adds 9 metrics (9 × $0.30 = $2.70) and about 0.46 GB of performance logs. The free 5 GB of logs is also used by the on-call Lambda logs, so ingestion may cost slightly more.

Grafana Cloud Free (metrics-server + kube-state-metrics + a collector shipping to Grafana Cloud):

| Item | Free tier limit (grafana.com/get) | This setup |
|---|---|---|
| Metrics | 10k billable series, 14 days retention | fits only with the collector's series filtered to the needed signals (estimate, not from the page) |
| Logs | 50 GB, 14 days retention | ≈ 1 GB pod/node logs: fits |
| Users | 3 active users | fits |
| Grafana bill | "Free forever access" | $0 |
| Collector CPU/RAM | not a Grafana charge | extra pods on the single `t3.small` node, which competes with the app pods for its capacity |
| Egress | not priced on either page read | data sent from the node to Grafana Cloud may add AWS data-transfer charges; check before choosing |
| RDS panels | — | still need CloudWatch data (`GetMetricData`, see the on-call cost table above) |

**Comparison:** about $52 a month for Container Insights (US East rates, before Sydney adjustment) against about $0 a month for Grafana Cloud Free plus collector capacity on the node and possible egress. The user chose Container Insights anyway (decision above: one AWS-native agent set shared with log shipping in #118, no collector to run on a 1-node cluster). The addon itself has no charge. Enhanced mode ($0.21 per 1M observations) is not used.
