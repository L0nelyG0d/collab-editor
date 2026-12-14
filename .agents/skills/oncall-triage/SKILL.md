---
name: oncall-triage
description: "Triage a collab-editor production alert (Telegram 🔴 page or a CloudWatch alarm) with read-only evidence: decide down, latency or 5xx, find the suspect deploy, and propose the next action. Use for: prod is down, 5xx alert, latency alarm, what broke in prod."
---

# On-call triage (read-only)

Turns a page from the alerts of `_docs/alerts.md` (#70, #71) into a short, checked diagnosis. It follows the same rules as the AI On-Call Responder (`infra/lambda/oncall/src/diagnose.py`), so a human and the responder reach the same conclusion.

## Rules

- **Read-only.** Never run a command that changes production: no `helm rollback`, `kubectl delete/rollout/scale/apply`, `terraform apply` or `aws … put/set/update`. Propose those to Damir or Yelkhan, who decide (`_docs/rules.md`).
- Never print secrets, tokens or raw user content; log evidence is counts by route and status, plus trace IDs.
- AWS calls use `--profile collab --region ap-southeast-2`.

## Steps

1. **Read the page.** Alarm name, state change time (UTC) and the 🩺 reply if the responder sent one. Classify it as **down** (no healthy targets or `/healthz` failing), **latency** (p95 over the SLO) or **5xx** (target 5xx = app errors; ALB 5xx only = pods restarting or unreachable).
2. **Metrics, last 15 minutes before the alarm:** ALB requests, target 5xx, ALB 5xx, p95 latency, healthy and unhealthy hosts (CloudWatch, the RED dashboard of #115).
3. **Suspect deploy.** `gh api repos/L0nelyG0d/collab-editor/deployments -f environment=production` (or the Actions "Deploy" runs): a production deploy whose job started up to 30 minutes before the alarm is the suspect. Diff it against the previous deploy: `gh api repos/L0nelyG0d/collab-editor/compare/<prev>...<suspect>`.
4. **Cluster state (read-only):**
   - `kubectl -n collab-prod get pods`, `kubectl -n collab-prod describe pod <pod>`: CrashLoopBackOff, OOMKilled, image pull errors
   - `kubectl -n collab-prod logs deploy/collab-editor --since=15m`: error records by route and status
   - `kubectl -n collab-prod top pods`: the node may be saturated
   - `helm -n collab-prod history collab-editor`: a failed upgrade was already rolled back by `--rollback-on-failure`
5. **Database:** `aws logs tail /aws/rds/instance/collab-editor-prod/postgresql --since 1h --profile collab --region ap-southeast-2` (#141): locks, connection limits, deadlocks.
6. **Decide and report.** Post one message (Telegram thread or the incident issue):

```
Incident <alarm> at <UTC time>: <down | latency | 5xx>
Evidence: requests <n>, target 5xx <n>, ALB 5xx <n>, p95 <s>, healthy <n>
Suspect: deploy <sha> (<title>) started <minutes> min before / none
Cause (likely): <one sentence, tied to the evidence>
Proposed action (needs an owner): <rollback with `helm -n collab-prod rollback collab-editor` | fix forward in #<issue> | none>
```

7. **Follow up.** Open a labelled bug issue (`bug` + area) for the cause, with a failing test first (`_docs/process.md`, TDD loop), and link the incident.

## Checklist

- [ ] Alarm classified as down, latency or 5xx
- [ ] Metrics of the 15 minutes before the alarm
- [ ] Suspect deploy checked (or "none" stated)
- [ ] Only read-only commands run
- [ ] Rollback proposed, not executed; failed deploy → history, not rollback
- [ ] Bug issue opened for the cause
