# Runbooks: top 5 failure modes

Course §3.6, issue #344. One page per failure mode: how it shows, what to check first, how to mitigate, how to know it is over. The alarm definitions, the Telegram channel and the AI On-Call Responder are in [`_docs/alerts.md`](../../_docs/alerts.md); its [Runbook section](../../_docs/alerts.md#runbook) holds the short first steps per alarm, and this file expands them. Deploys and rollbacks: [`_docs/deploy.md`](../../_docs/deploy.md). Real incident behind failure mode 2: [postmortem-01](postmortem-01.md). Drills that exercise modes 1 and 5: [chaos-game-day.md](chaos-game-day.md).

## Before you start

- Access: AWS profile `collab`, region `ap-southeast-2` (`_docs/rules.md`). Kubeconfig: `aws eks update-kubeconfig --profile collab --region ap-southeast-2 --name collab-editor-prod`.
- Production is namespace `collab-prod`, Helm release and Deployment `collab-editor`, pod label `app.kubernetes.io/name=collab-editor` (a failed migrate Job's pod has it too; add `,!job-name` to the selector to leave it out). It runs **one app replica** (`replicaCount: 1`, `values.yaml`; HPA off while collaboration rooms are process-local), so a lost pod is an outage until its replacement is ready.
- Never print the runtime Secret or a Secrets Manager value in a shared or logged terminal (`_docs/deploy.md`, "Troubleshooting"). Actions logs are public.
- Read the 🩺 diagnosis reply under the Telegram alert first: it names the alarm type, ALB numbers of the last 15 minutes, a production deploy that started up to 30 minutes before, its diff and the rollback command (`_docs/alerts.md`, "AI On-Call Responder"). It is read-only advice; check it before acting on it.
- Changing production (rollback, scaling, Secret, Terraform) needs the owner's approval (`_docs/rules.md` §1). Record what you did and when (UTC) for the postmortem.

| # | Failure mode | Usual signal | Severity |
|---|---|---|---|
| 1 | [App unavailable: no ready pod](#1-app-unavailable-no-ready-pod) | 🔴 `collab-editor-prod-canary-down`, then `collab-editor-prod-down` | every user |
| 2 | [A bad or stale version is in production](#2-a-bad-or-stale-version-is-in-production) | a deploy, then 5xx or a wrong SHA; no alarm for an old but working version | every user |
| 3 | [Database unreachable or out of connections](#3-database-unreachable-or-out-of-connections) | `/healthz` 503, pods not ready, `too many clients already` | every user |
| 4 | [Elevated 5xx or slow responses](#4-elevated-5xx-or-slow-responses) | 🔴 `collab-editor-prod-5xx-rate` or `-latency-p95` | some or all users |
| 5 | [AI provider (Gemini) failing](#5-ai-provider-gemini-failing) | AI actions answer 503 (`ai_unavailable` once the breaker is open); editing still works | one feature |

If an alarm did not reach Telegram at all, start with "Alert did not arrive" in [`_docs/alerts.md`](../../_docs/alerts.md#runbook).

## 1. App unavailable: no ready pod

**Signal.** 🔴 `collab-editor-prod-canary-down` (the public `/healthz` fails; 70 s in the drill of 2026-12-17, #369), then `collab-editor-prod-down` (target group `HealthyHostCount` < 1 for 1 minute; 3 m 46 s in the drill of 2026-12-16). Users get 502/503 on every page.

**How it heals by itself.** The Deployment replaces a pod that exits or is deleted. A new pod gets traffic once its readiness probe (`GET /healthz`, every 10 s, 3 failures) passes; liveness only checks the TCP port, so a database blip does not restart the pod (`templates/deployment.yaml`). A rollout uses `maxSurge: 1`, `maxUnavailable: 0`, so a normal deploy never removes the only ready pod first. Helm runs with `--rollback-on-failure`, so a release whose pods never become ready is rolled back by the deploy itself.

**Check.**
1. `curl -sS -o /dev/null -w '%{http_code}\n' https://collabeditor.com/healthz`: 503 means the app runs but cannot reach the database (go to [mode 3](#3-database-unreachable-or-out-of-connections)); 502/504 means no pod answers.
2. `kubectl -n collab-prod get pods -l 'app.kubernetes.io/name=collab-editor,!job-name' -o wide` and `kubectl -n collab-prod describe pod <pod>`: `CrashLoopBackOff`, `OOMKilled` (memory limit in `values.yaml`), `ImagePullBackOff` (the tag is not in ECR: `_docs/deploy.md`, "Troubleshooting"), `Pending` (no room on the node: `kubectl describe node`, Cluster Autoscaler in `_docs/deploy.md`, "Node autoscaling").
3. `kubectl -n collab-prod logs deploy/collab-editor --since=15m` (add `--previous` for a crashed container).
4. Did a deploy just run? Last Deploy run in GitHub Actions, and `helm -n collab-prod history collab-editor`.
5. If the pod is ready but the ALB still has no healthy target: Traefik (`kubectl -n traefik get pods`) and the host-less `/healthz` rule (`ingress.healthCheckRoute: true` in `values-prod.yaml`).

**Mitigate.**
- Caused by a deploy: roll back as in [mode 2](#2-a-bad-or-stale-version-is-in-production).
- `OOMKilled` under real load: raise the memory limit through a branch and a deploy, not by `kubectl edit` (Helm would undo it).
- Node full or lost: check that the node group has a ready node (`kubectl get nodes`); the autoscaler adds one up to `node_max_size`.

**Recovered when** `/healthz` returns 200, the pod is `Ready`, and Telegram shows ✅ for both alarms.

## 2. A bad or stale version is in production

**Signal.** Errors or broken behaviour right after a production deploy (often followed by mode 4's alarm and a responder reply naming the deploy), or the running image is not the commit you expect. A rollback to an older version that still answers `/healthz` breaks no alarm: that is how [postmortem-01](postmortem-01.md) went unnoticed by alerting.

**Check.**
1. What runs: `kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.template.spec.containers[0].image}'`. The tag is the commit SHA; compare it with `git rev-parse origin/main` and the last green Deploy run.
2. Release history: `helm -n collab-prod history collab-editor`.
3. Waiting deploy runs that could still roll prod back: `gh run list --workflow deploy.yml --status waiting`. Only the run for the head of `main` should ever be approved (`_docs/deploy.md`, "Normal deploy" step 3).

**Mitigate.**
- Bad new version: `helm -n collab-prod rollback collab-editor <revision> --wait` (revision from the history), then revert the commit on `main`, or the next deploy brings the fault back (`_docs/deploy.md`, "Roll back"). The schema is never rolled back, which is why schema changes must stay additive.
- Old version running (a stale run was approved): deploy the head of `main` again with a manual Deploy run (`workflow_dispatch` from `main`; `scripts/ci-guard.sh` needs a green CI push run for that commit), then approve that run only.
- A stale run waiting at the gate: `gh run cancel <id>`. Since #281, `deploy-prod` refuses a SHA that is not the head of `main` before any AWS access (`scripts/deploy-guard.sh`), and the `supersede` job cancels such waiting runs when a newer run reaches the gate (`scripts/supersede.sh`; seen working on 2026-12-16, see postmortem-01).

**Recovered when** the image tag equals the intended commit, the Deploy run's smoke test passed, and the error rate is back to normal on the RED dashboard (`https://obs.collabeditor.com`).

## 3. Database unreachable or out of connections

**Signal.** `/healthz` answers 503 `database unavailable` (it pings the database), the pod drops out of readiness, then `collab-editor-prod-down`. Or only some requests fail with `too many clients already` in the app or RDS logs.

**Facts that shape the response.** Production and dev share one RDS instance, `collab-editor-prod` (`db.t4g.micro`, `max_connections` about 80 to 110; `_docs/deploy.md`, "PgBouncer"). Each app pod opens up to `db.maxConns: 10` pooled connections plus one direct `LISTEN` connection. PgBouncer is **off** in the repository's prod values (`deploy/helm/pgbouncer/values-prod.yaml`: `enabled: false`), so the app connects directly unless the owner switched it on.

**Check.**
1. RDS state: `aws rds describe-db-instances --db-instance-identifier collab-editor-prod --profile collab --region ap-southeast-2 --query 'DBInstances[0].DBInstanceStatus'` (expect `available`; `modifying`, `rebooting`, `backing-up` or `storage-full` explain an outage).
2. RDS CPU, free storage and `DatabaseConnections` in the console or the RED dashboard.
3. PostgreSQL errors (failed connections, `too many clients already`, deadlocks): `aws logs tail /aws/rds/instance/collab-editor-prod/postgresql --since 1h --profile collab --region ap-southeast-2` (`_docs/alerts.md`, "RDS PostgreSQL errors").
4. App side: `kubectl -n collab-prod logs deploy/collab-editor --since=15m`, and the pool counters in the `sync_stats` log records (`pool_acquired`, `pool_empty_acquire_count`, `pool_acquire_wait`; LogQL in `_docs/alerts.md`, "Sync pod statistics").
5. If PgBouncer is on: `kubectl -n collab-prod logs deploy/pgbouncer` and `SHOW POOLS` (`_docs/deploy.md`, "PgBouncer", "Check it").

**Mitigate.**
- RDS not `available`: wait for the operation the console shows; the pods become ready by themselves once `/healthz` passes (no restart needed, liveness does not depend on the database).
- Out of connections: find who holds them (`SELECT usename, datname, state, count(*) FROM pg_stat_activity GROUP BY 1,2,3 ORDER BY 4 DESC;`). A load test or dev rollout on the shared instance is the usual cause: stop it. Do not raise `db.maxConns` above what `replicas × maxConns + LISTEN + dev` fits in `max_connections`.
- Never drain two nodes at once while PgBouncer runs with two replicas (connection peak above `max_connections`, `_docs/deploy.md`).
- Restore from backup only for data loss, never for an outage, and only with the owner (steps and measured times: [backup-restore-drill.md](backup-restore-drill.md)).

**Recovered when** `/healthz` returns 200, the RDS error log is quiet, and `DatabaseConnections` is back under the limit with room.

## 4. Elevated 5xx or slow responses

**Signal.** 🔴 `collab-editor-prod-5xx-rate` ((target 5xx + ALB 5xx) / requests > 5 % in 2 of 3 minutes with at least 20 requests a minute) or 🔴 `collab-editor-prod-latency-p95` (p95 > 1 s in 3 of 5 minutes).

**Check.**
1. Responder reply: target 5xx (the app answers errors) or ALB 5xx only (pods restarting or unreachable); a deploy in the last 30 minutes is named with its diff.
2. App errors by route: `kubectl -n collab-prod logs deploy/collab-editor --since=15m`, or Grafana Explore (Loki) `{namespace="collab-prod", container="app"}` with error level; trace IDs in those records open the trace (OpenTelemetry, #117).
3. Saturation: `kubectl -n collab-prod top pods` and `kubectl top nodes` (app limits: 1500m CPU, 256Mi memory, `values.yaml`); RDS CPU and connections ([mode 3](#3-database-unreachable-or-out-of-connections)).
4. A known source: a load test against prod, or the AI endpoint returning 503 ([mode 5](#5-ai-provider-gemini-failing)); AI 503s count as target 5xx.
5. Edge: 429 for normal users means the Traefik rate limit (`ingress.rateLimit`, a load-test overlay left in place); 404 from Traefik means a missing Host rule (`_docs/deploy.md`, "Troubleshooting").

**Mitigate.**
- Started with a deploy: roll back ([mode 2](#2-a-bad-or-stale-version-is-in-production)).
- Load test: stop it; raise a threshold only for an approved test window (`_docs/alerts.md`).
- Node saturated: the Cluster Autoscaler can add a node for pending pods, but the app stays at one replica; reduce the load source first.
- One failing route: if it is a non-essential feature, leave the rest of the app serving and fix forward through the normal process.

**Recovered when** Telegram shows ✅ for the alarm and the RED dashboard error rate and p95 are back under the thresholds.

## 5. AI provider (Gemini) failing

**Signal.** `POST /api/documents/{id}/ai` (Summarize, Improve) answers 503. The web editor has no AI button yet (no caller in `frontend/src` on 2026-12-16), so API clients see it first. Everything else (open, edit, sync, save) keeps working: that is the designed degradation (ADR 0010). Enough AI 503s can trigger mode 4's 5xx alarm.

**How it degrades.** Each try has a 10 s timeout; 429, 5xx, network errors and timeouts are retried twice with backoff. After 5 failures in a row the per-pod circuit breaker opens and answers `503 {"error":"ai_unavailable"}` without calling Gemini; after 30 s one trial call goes through (`backend/ai.go`, `_docs/plan.md`). A 400 from Gemini is treated as refused input (422) and does not count. With no `GEMINI_API_KEY` the feature is off and every call answers 503 at once (README, configuration table).

**Check.**
1. App logs name the error only, never the key or text: `kubectl -n collab-prod logs deploy/collab-editor --since=15m | grep -i 'ai upstream'` (`ai upstream returned an error` with `upstream_status`, `ai upstream request timed out`, `ai upstream request failed`).
2. Is the feature configured? List only the key names of the runtime Secret, never the values: `kubectl -n collab-prod get secret collab-editor-runtime -o json | jq -r '.data | keys[]'` (`runtimeSecretName` in `values.yaml`).
3. Google's side: the Gemini API status page and the key's quota in Google AI Studio (429 means quota).

**Mitigate.**
- Provider outage or quota: nothing to change; the breaker keeps the app fast and retries every 30 s. Tell users the AI actions are temporarily off.
- Bad or revoked key, or a wrong `GEMINI_MODEL` (Gemini 404, counted as a failure): the owner updates the runtime Secret and redeploys (README; never paste the key in a terminal that is logged).
- If the AI 503s alone are paging the 5xx alarm, that is expected behaviour of the alarm, not a second incident.

**Recovered when** a Summarize call returns 200, and the `ai upstream` warnings stop.
