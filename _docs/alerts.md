# Production alerts to Telegram

Course §2.4 (outage and SLO phone alerts) and §3.5 (SLO alert rules wired to the phone channel). Issue #70. Terraform: `infra/environments/prod/alerts.tf`. Lambda: `infra/lambda/oncall/`. CI: `.github/workflows/oncall.yml`.

## How it works

```
users ─▶ ALB (aws_lb.main) ─▶ Traefik ─▶ prod pods
           │ metrics every minute
           ▼
   CloudWatch alarms ──ALARM / OK──▶ SNS topic collab-editor-prod-alerts
                                         │
                                         ▼
                              Lambda collab-editor-prod-oncall
                              (reads bot token + chat id from
                               Secrets Manager collab-editor-prod/oncall)
                                         │ HTTPS
                                         ▼
                              Telegram group "collab-editor alerts"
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

No resource here can upgrade the plan.

## Owner steps (Damir or Yelkhan)

Nothing in AWS changes until these are done. Profile `collab`, region `ap-southeast-2`.

1. **Init.** `alerts.tf` uses the `hashicorp/archive` provider to zip the Lambda. Run `terraform -chdir=infra/environments/prod init`; it adds the provider to `.terraform.lock.hcl`. Commit the lock file change through an issue branch.
2. **Plan and approve.** `terraform -chdir=infra/environments/prod plan` must show only additions: the SNS topic and subscription, the secret (no version), the log group, the IAM role and policy, the Lambda and its permission, and 3 alarms. Nothing may change or be destroyed.
3. **Apply** after approval.
4. **Set the secret value** once. Create the file locally, never commit it, delete it afterwards:
   ```sh
   umask 077   # the file is readable only by you
   cat > /tmp/oncall-secret.json   # paste: {"telegram_bot_token": "<from @BotFather>", "telegram_chat_id": "<-100…>"} then Ctrl-D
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
   Expected: 🔴 in the group within seconds, ✅ about a minute later. If nothing arrives, check the Lambda logs: `aws logs tail /aws/lambda/collab-editor-prod-oncall --profile collab --region ap-southeast-2 --since 10m`.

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
- The Lambda role can write only its own log group and read only this secret.
- The Lambda never logs the token; error messages carry the Telegram description or the error type, never the request URL. The token's format is checked when the secret is read, so a pasted space cannot end up in a URL error.

## Known limits

- A page that still fails after Lambda's 2 automatic retries (secret not set, Telegram down) is only visible in the Lambda logs. A dead-letter queue with an e-mail subscription would make it visible; not added to stay small.
- The 5xx alarm needs the second bad minute plus the ALB metric delay, so about 2 minutes; the failure drill (§3.6) measures the real time.

## Next

The AI On-Call Responder attaches a diagnostic packet (recent metrics, recent deploys and commits, suspected cause) to every 🔴 message, using strictly read-only access.
