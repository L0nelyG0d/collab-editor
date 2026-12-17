# Problems

The team's register of real defects and unfinished work. Optional ideas belong in `updates.md`. GitHub issues hold the full description and the handoff comments; this file is the short overview. How to use it: `process.md`, "Teamwork and handoff" and the Handoff Protocol.

**Before starting:** read the newest copy (`git fetch && git show origin/main:_docs/problems.md`), then check the issue's comments and `git branch -r`, because a claim shows there first.

- Priority: **P1** data loss, security or a blocked release; **P2** a real defect with limited effect; **P3** minor
- Status: `open`, `in progress`, `handoff` (free to continue now, see the last issue comment), `in review` (waits for QA or the reviewer), `blocked`, `solved`

Register reconciled with `main` at `a29911e` on 2026-12-16 (#347). Merge references below concern repository changes. Live checks are cited separately.

## Overview

| ID | Priority | Problem | Issue | Status | Held by / branch |
|---|---|---|---|---|---|
| P-28 | P2 | Traefik tracing (once on): a client's `traceparent` forces Traefik's sampling and its `tracestate` reaches the proxy span. No supported Traefik v3.8 option; Traefik's tracing stays off except for the owner's short check (`_docs/alerts.md` "Traces") | #358 | open | - |
| P-29 | P2 | Chaos Game Day drills (§3.6) not run: runbooks, postmortem-01 and the drill plan are written, the two drills need AWS access and an owner window | #344 | in review (docs); drills open | `issue-344-chaos-runbooks` |
| P-35 | P3 | Trash paging tests redraw the remaining rows after each restore | #363 | in review | PR #372, `issue-363-trash-rerender` |
| P-36 | P2 | Telegram alerts miss the 2-minute target: 3m46s (down), 5m27s (5xx) | #369 | canary live, outage page measured at 70 s and 89 s; evidence in review, 5xx path open | `issue-369-drill-evidence` |

## Details

### P-29 Chaos Game Day drills run, evidence in review
- **Where:** `docs/infra/chaos-game-day.md` (plan + results), `docs/infra/RUNBOOKS.md`, `docs/infra/postmortem-01.md`, `docs/infra/chaos/drill-1/`, `docs/infra/chaos/drill-2/`
- **Done:** runbooks for 5 failure modes; postmortem-01 on the 2026-12-14 stale deploy rollback (#281); a drill plan. On 2026-12-16 in an owner-approved window: 1A (pod deleted, replaced in 3 s, ~4 s of 503, no page as expected), 1B (scale to 0 for 4 minutes: page, diagnosis, recovery captured, plus the 5xx page), drill 2 (AI off, 503s, editor edits persisted, 5xx page, diagnosis, recovery). Results table filled and evidence committed on `issue-344-chaos-evidence`.
- **Left:** QA on the evidence and the two findings #369 (alert latency misses the 2-minute target) and #370 (diagnosis has no app log evidence).

### P-36 Alert latency misses the 2-minute target
- **Where:** `infra/environments/prod/alerts.tf` (`prod_down`, `prod_5xx_rate`), `_docs/alerts.md` timing section
- **Cause:** ALB one-minute metrics are evaluated by CloudWatch minutes after the minute they describe; drill 1B paged at T0 + 3m46s and drill 2 at first server-logged 503 + 5m27s (16:09:18 → 16:14:45).
- **Done:** owner chose the faster signal (2026-12-17). `infra/environments/prod/canary.tf` and `infra/lambda/canary/`: the public `/healthz` is probed every 15 s and a high-resolution alarm pages through the same topic.
- **Measured (2026-12-17):** applied at `ddedd5e`; drill 1B repeated, page after 70 s (`docs/infra/chaos/drill-1b-repeat/`); drill 3, database unreachable, page after 89 s (`docs/infra/chaos/drill-3-database/`).
- **Left:** decide what to do about the 5xx path, which the canary does not shorten. Evidence of the first drills: `docs/infra/chaos/`.

### P-37 On-call diagnosis has no app log evidence
- **Where:** `infra/environments/prod/alerts.tf` (`oncall_loki_url`, `oncall_loki_user`) and the Loki read token in SSM
- **Cause:** the variables default to empty, so the Lambda logs `Logs unavailable: not configured` on every page.
- **Left:** owner sets the Grafana Cloud Loki URL/user and token, applies, and verifies a test page lists app error routes.

## Solved

Move the row here with the merge commit; delete it after the next full check.

| ID | Problem | Issue | Solved in |
|---|---|---|---|
| P-05 | The deploy role and the dev database user can reach production | #44, #11 | PR #45, `3b4a991`: two deploy roles, rights per namespace, dev user `collab_dev`; applied and checked 2026-12-11 |
| P-08 | Members can forge cursor and comment names, or store broken Yjs data | #46 | #46, decision 2026-12-11 |
| P-10 | Saved versions cannot be deleted: at 50, saving and restoring stop | #43 | PR #103, `967df52`: owner deletes any version, an editor their own; follow-up flakiness in #111 |
| P-01 | Login limits are shared by all users in production | #30 | [`958b873`](https://github.com/L0nelyG0d/collab-editor/commit/958b873) |
| P-02 | Compaction can delete updates while two pods overlap | #31 | [`7698738`](https://github.com/L0nelyG0d/collab-editor/commit/7698738) |
| P-03 | HTTPS and subdomain rollout (#289, #326) | #11 | [`5b1695d`](https://github.com/L0nelyG0d/collab-editor/commit/5b1695d) |
| P-04 | No browser tests on `main` | #9 | [`d0834ca`](https://github.com/L0nelyG0d/collab-editor/commit/d0834ca) |
| P-06 | Log out deletes unsynced edits of closed documents | #32 | [`16bf911`](https://github.com/L0nelyG0d/collab-editor/commit/16bf911) |
| P-07 | No storage limits per user | #33 | [`20b52a8`](https://github.com/L0nelyG0d/collab-editor/commit/20b52a8) |
| P-09 | README hostnames and deployment guide (#42, #326). Submission refresh tracked in #347 | #16, #11 | [`f5d210d`](https://github.com/L0nelyG0d/collab-editor/commit/f5d210d) |
| P-11 | RDS PostgreSQL log export. Live QA recorded in #297 | #141 | [`ead46e8`](https://github.com/L0nelyG0d/collab-editor/commit/ead46e8) |
| P-12 | Titles and usernames with a NUL byte or invalid UTF-8 answer 500 | #214 | [`afc4751`](https://github.com/L0nelyG0d/collab-editor/commit/afc4751) |
| P-13 | One slow sync join holds the join gate, so no document opens on the pod | #225 | [`da47288`](https://github.com/L0nelyG0d/collab-editor/commit/da47288) |
| P-14 | The sync join budget does not bound memory for large logs or snapshots | #226 | [`da47288`](https://github.com/L0nelyG0d/collab-editor/commit/da47288) |
| P-15 | Every pod start locks `documents` and `doc_updates` with the schema DDL | #178 | [`e25d6c2`](https://github.com/L0nelyG0d/collab-editor/commit/e25d6c2) |
| P-16 | A stale deploy run waits for approval, blocks newer runs and can roll prod back | #281 | [`83c4808`](https://github.com/L0nelyG0d/collab-editor/commit/83c4808) |
| P-17 | No pre-deploy migration Job: pods apply the schema at start | #295 | [`e692e5c`](https://github.com/L0nelyG0d/collab-editor/commit/e692e5c) |
| P-18 | Restrict production role trust to the main deployment workflow. Environment settings remain an owner control | #296 | [`34c2614`](https://github.com/L0nelyG0d/collab-editor/commit/34c2614) |
| P-19 | RDS log export and on-call drift. Infrastructure code linked here, live apply and QA in [#297](https://github.com/L0nelyG0d/collab-editor/issues/297) | #297 | [`ead46e8`](https://github.com/L0nelyG0d/collab-editor/commit/ead46e8) |
| P-20 | collab-prod guard against raised login/register limits keyed on the overlay's name/flag; chart limits and deploy-eks.sh refusal not run in CI | #224 | [`c8494d9`](https://github.com/L0nelyG0d/collab-editor/commit/c8494d9) |
| P-21 | A failed `kubectl apply` of the runtime Secret prints its values into the public Actions log | #315 | [`1598053`](https://github.com/L0nelyG0d/collab-editor/commit/1598053) |
| P-22 | A failed job's error cut mid-UTF-8 or holding NUL is not recorded on a UTF8 database; the job waits for its lease | #349 | [`e96afd5`](https://github.com/L0nelyG0d/collab-editor/commit/e96afd5) |
| P-23 | #190 owner steps: `apply_immediately` would apply other pending RDS changes; the fallback would log parameter values | #350 | [`e96afd5`](https://github.com/L0nelyG0d/collab-editor/commit/e96afd5) |
| P-24 | `DATA_MODEL.md`, ADR 0004 and a comment still describe the `job_runs` purge; no `jobs` retention | #351 | [`e96afd5`](https://github.com/L0nelyG0d/collab-editor/commit/e96afd5) |
| P-25 | Two DashboardPage paging tests (#209) time out at 5 s in CI now and then | #359 | [`c88244c`](https://github.com/L0nelyG0d/collab-editor/commit/c88244c) |
| P-26 | #190 revert step does not revert: removing the optional+computed `parameter_group_name` keeps the custom RDS group | #360 | [`e96afd5`](https://github.com/L0nelyG0d/collab-editor/commit/e96afd5) |
| P-27 | Tracing (once on): a client-chosen trace ID forced the app's sampling and its `tracestate` was copied onto every span | #352 | [`dba850e`](https://github.com/L0nelyG0d/collab-editor/commit/dba850e) |
| P-30 | Compaction interrupted a streaming snapshot join | #247 | [`9d83408`](https://github.com/L0nelyG0d/collab-editor/commit/9d83408) |
| P-31 | Presence dropped while waiting for a join slot | #255 | [`d517ac4`](https://github.com/L0nelyG0d/collab-editor/commit/d517ac4) |
| P-32 | Compaction at the streamed row sequence forced a resync | #256 | [`9d83408`](https://github.com/L0nelyG0d/collab-editor/commit/9d83408) |
| P-33 | Repeated snapshot decompression on partial reads | #257 | [`9d83408`](https://github.com/L0nelyG0d/collab-editor/commit/9d83408) |
| P-34 | Heap regression threshold missed excessive join memory | #258 | [`d517ac4`](https://github.com/L0nelyG0d/collab-editor/commit/d517ac4) |

## Historical investigation notes

These notes describe the original failures and the actions pending at the time. Use the tables above for current status. See [deployment instructions](deploy.md) for operational procedures.

### P-21 A failed Secret apply prints the Secret
- **Where:** the three `kubectl apply -f -` of the runtime Secret in `scripts/deploy-eks.sh`
- **Cause:** only stdout was hidden. On a refused or dropped patch kubectl prints the whole patch on stderr, with the database password and the JWT secret. Found by QA of PR #311. The logs of all 98 finished Deploy runs were searched on 2026-12-15: no such output, so no rotation.
- **Done:** one function, `apply_runtime_secret`, hides kubectl's stderr and prints the step and a one-word reason (also for 401 and 422), and keeps kubectl's exit code. The collab-dev URL check hides jq's error, and the manual recipe in `deploy.md` hides kubectl's. `scripts/test-deploy-eks.sh` 5 covers the direct route, the PgBouncer route and both fallbacks.
- **Left:** QA and review; a green Deploy run after the merge.

### P-17 No pre-deploy migration Job
- **Where:** `deploy/helm/collab-editor/templates/` (no hook), `scripts/deploy-eks.sh`, `deploy/k8s/deployer-rbac.yaml` (no `jobs` rule), `backend/main.go` (`server migrate`, start-time `ensureSchema`)
- **Cause:** `server migrate` exists (#178) but nothing runs it before a rollout; the new pods apply the schema themselves. Found by the QA audit of #11, criterion 8.
- **Done:** groomed, decision recorded: a Helm `pre-install,pre-upgrade` hook Job runs `server migrate`; the start-time check stays as a no-op guard. Implemented: `templates/migrate-job.yaml` (direct URL from `DATABASE_LISTEN_URL`), `deploy-eks.sh` prints the Job logs on failure, `batch/jobs` in both Roles, chart test 8, docs.
- **Left:** review and QA; an admin applies `deployer-rbac.yaml` BEFORE the merge's deploy (else the deploy fails); one green Deploy run with the Job in dev and prod; the failing-migration drill on dev (`deploy.md`, owner approval).

### P-18 The `production` environment is not locked to main
- **Where:** GitHub environment `production` settings; the prod OIDC role trusts only `environment:production`.
- **Cause:** `deployment_branch_policy` null, `prevent_self_review` false, `can_admins_bypass` true: a branch workflow can reach prod credentials. QA audit of #11, criterion 9.
- **Done (code, #296):** the prod role's AWS trust also requires `ref = refs/heads/main` and `job_workflow_ref = deploy.yml@refs/heads/main` (`oidc.tf`, test `tests/test_github_oidc_trust.py`); `deploy-prod` runs `scripts/prod-env-guard.sh` before any AWS access (test `scripts/test-prod-env-guard.sh`, CI job `workflows`).
- **Left:** review and QA; owner steps in `deploy.md`, "Production environment (#296)": environment settings (main only, prevent self-review, admin bypass decision) before the merge, then the targeted `terraform apply` of `aws_iam_role.github_deploy`.

### P-19 Prod Terraform drift
- **Where:** `infra/environments/prod` (`aws_cloudwatch_log_group.rds_postgresql`, `aws_db_instance.main`, `aws_iam_role_policy.oncall`, `aws_lambda_function.oncall`)
- **Cause:** #141 and the #118 on-call changes were merged but never applied; the plan exits 2 (1 add, 3 change). QA audit of #11, criteria 4 and 15.
- **Left:** owner reviews the plan and cost, applies, then verifies (plan exits 0, PostgreSQL log lines in CloudWatch, Lambda runs the merged code). Related: P-11.

### P-16 A stale deploy run blocks newer runs and can roll prod back
- **Where:** `.github/workflows/deploy.yml` (workflow-level `concurrency: deploy`), `scripts/deploy-guard.sh`
- **Cause:** a run waiting for the `production` approval held the group; newer runs queued behind it; approving the old run deployed an old image.
- **Done:** no workflow-level group; job-level groups (never cancelling a running rollout); a `supersede` job cancels older runs that are only waiting; `deploy-prod` refuses a SHA that is not the head of `main` before any AWS access. Test: `scripts/test-deploy-guard.sh` (CI job `chart`), reproduced first as `test: reproduce #281`.
- **Left:** QA and review. actionlint was not run locally (no Docker); the CI `workflows` job runs it. An old run is cancelled only when a newer one reaches the gate.
- **#291:** the `supersede` selection moved to `scripts/supersede.sh` (older run, `waiting`, `production` only, not the head of `main`, same workflow, branch and repository; read again before the cancel) with offline tests `scripts/test-supersede.sh` (CI job `chart`); `deploy-prod` no longer needs `supersede` to succeed (`!cancelled()`). Reproduced first as `test: reproduce #291`.

### P-01 Login limits are shared by all users in production
- **Where:** `clientIP` in `backend/ratelimit.go`
- **Cause:** it uses the peer address, which behind Traefik is the same for everyone. The whole site gets 10 registrations and 30 failed logins per 15 minutes.
- **Done:** `TRUSTED_PROXIES` names the proxies whose `X-Forwarded-For` counts; set in the Helm chart; tested. Redone as `test: reproduce #30` then `fix: #30`; the regression test drives `run()` from the environment.
- **Left:** QA and review. After the deploy, use up the register limit from one address and check that another address still gets through.

### P-02 Compaction can delete updates while two pods overlap
- **Where:** `update`, `join` and `maybeAskCompact` in `backend/sync.go`; the `RollingUpdate` strategy in `deploy/helm/collab-editor/templates/deployment.yaml`
- **Cause:** a room does not notice rows written by another process, so it can ask a client that lacks them for the snapshot.
- **Done:** a room that finds a gap closes its connections with 1001 and the clients resync; a two-server test reproduces the loss without the fix.
- **Left:** QA and review.

### P-03 The public endpoint is plain HTTP, for testing only
- **Decision (2026-12-10):** the `.kz` domain and HTTPS are postponed. Until then the HTTP endpoint is a test environment: no real users, no real passwords, no private documents.
- **Decision (2026-12-14):** resumed. The instructor allowed a `.com` domain instead of `.kz`, so the `.kz` hosting rules do not apply. `domain_name` now accepts any lowercase hostname.
- **Where:** `values-prod.yaml` (`appEnv: development`), `PROD_URL` in `deploy.yml`. Terraform already has the HTTPS listener and certificate, enabled by `domain_name`.
- **Effect:** passwords and session cookies travel unencrypted.
- **Done:** `collabeditor.com` registered at Porkbun (2026-12-14). Terraform manages its Route 53 zone (`dns.auto.tfvars`, `_docs/deploy.md`, "Domain and HTTPS").
- **Done (2026-12-14):** zone applied and delegated from Porkbun; the A record `collabeditor.com` → ALB exists, so the domain serves the app over plain HTTP.
- **Correction (2026-12-14):** the SCP is a region restriction, not a KMS ban: simulated with `aws:RequestedRegion=ap-southeast-2`, `kms:Encrypt` and `CreateListener` are allowed. What fails is calls from the CLI credentials of `aws login` (profile `collab`) that make AWS act on our behalf with KMS: ACM `RequestCertificate` and ELB `CreateListener` with a certificate both fail with AccessDenied "An unknown error occurred", while the same role in the console succeeds. The first apply had switched the HTTP listener to redirect before the certificate failed, so prod was down for about 3 minutes until it was set back to forward.
- **Done (2026-12-14):** the certificate and the HTTPS listener were created in the console (the CLI calls failed as above) and imported into Terraform; Terraform added the validation record, the tags and the HTTP → HTTPS redirect. `https://collabeditor.com` answers (`/healthz` 200, `/api/me` 401, Amazon RSA 2048 certificate until 2027-06-30, renewed by ACM); the targeted plan shows no changes.
- **Done (2026-12-15):** merged (`edfe00f`) and deployed (`41510e3`, run 49375005627): prod runs `APP_ENV=production`, the session cookie is `Secure`, the smoke test uses `https://collabeditor.com`. Before it, a stale run from 2026-12-12 was approved and prod ran `c2d3e87` for about 10 minutes (#281).
- **In review (2026-12-15):** HSTS through a Traefik `headers` Middleware in the chart, branch `issue-277-hsts`; verify with `curl -sI https://collabeditor.com` after the deploy.
- **Done (2026-12-15):** HSTS live (#277, `035353b`, run 49379980342): `max-age=31536000` on every path. CI runs the prod Terraform tests (#278, `74bb3f7`); `dns.auto.tfvars` is now tracked. A stale waiting deploy run can no longer roll prod back (#281, `83c4808`). The owner created a certificate for `collabeditor.com` + `*.collabeditor.com` in the console and set it on the HTTPS listener; Terraform still holds the old one until #289 imports it, so do not apply before #289. SSL Labs: **A+** on both ALB addresses, TLS 1.2/1.3 only (`docs/infra/tls-proof.png`, `docs/infra/tls-proof-endpoints.png`).
- **In review (2026-12-15):** #289 and the route side of #250 on `issue-289-subdomains`: Terraform has the wildcard SAN, one deduplicated validation record and alias records for `api.`, `dev.`, `obs.`; the chart serves `collabeditor.com` + `api.` from prod (plus a host-less `/healthz` for the ALB health check), `dev.` from `collab-dev`, a 302 from `obs.` to the RED dashboard, HSTS `includeSubDomains`, and refuses production's hosts, the ALB name and wildcards outside `collab-prod`. The certificate import and the targeted apply are owner steps (`_docs/deploy.md`, "Import the wildcard certificate"); until the import, a plan would replace the certificate.
- **In review (2026-12-15):** #284 on `issue-284-hsts-order`: the app Ingress lists the HSTS middleware before the rate limit, so Traefik's own 429 carries `Strict-Transport-Security` (checked with Traefik v3.6 in Docker); `make test-chart` check 9 keeps HSTS first on every Ingress.
- **Left:** QA and review; the owner's import, plan approval and apply; after the deploy, `curl` checks of the four hosts; a live login and `wss://` check with a real account.

### P-04 No browser tests on `main`
- **Where:** `e2e/`, `scripts/e2e-server.sh`, `.github/workflows/e2e.yml` on the branch
- **Done:** register, create, write and reload; two users editing together. `make e2e` passes locally, also three times in a row.
- **Left:** QA and review. Check the first run of the E2E workflow after the merge, since it starts only on `main`.

### P-06 Log out deletes unsynced edits of closed documents
- **Where:** `logout` in `frontend/src/auth/AuthContext.tsx`; only an open `EditorPage` registers a guard
- **Done:** unsynced documents are noted in `localStorage`; log out asks before clearing, online too.
- **Left:** QA (including a real browser) and review.

### P-07 No storage limits per user
- **Where:** `saveVersion` in `backend/versions.go`, `createDocument` and `duplicateDocument` in `backend/documents.go`
- **Decision (2026-12-10):** temporary, configurable: 100 documents per user, 50 versions per document, plus a limit on total storage. To be reviewed later.
- **Done:** the limits through environment variables and Helm values, 200 MB per owner as the proposed total, live edits included.
- **Left:** QA and review. The user confirmed 200 MB for now. The number of accounts is not limited, so many accounts together can still fill the database.

### P-09 Docs behind the code
- README says the AWS architecture is pending and leaves out link access, trash and the toolbar. `questions.md` Q1 also says pending. `_docs/deploy.md` is in PR #42. `plan.md` names the accent `#2563eb`, `DESIGN.md` `#2142C4`.
- **Left:** README and `plan.md` in #16.

### P-11 RDS PostgreSQL logs are not exported to CloudWatch
- **Where:** `aws_db_instance.main` in `infra/environments/prod/main.tf`. The Semgrep triage (#62) identified the missing PostgreSQL log export.
- **Done:** the issue branch enables the export after Terraform creates a seven-day log group. [Alerts runbook](alerts.md#runbook) documents the logs and their cost.
- **Left:** QA and review, owner approval of the plan and cost before any apply (#11), and verification that PostgreSQL log lines arrive in CloudWatch after deployment.

### P-12 Titles and usernames with a NUL byte or invalid UTF-8 answer 500
- **Where:** `validTitle` (create, rename, version names); the `{username}` path values and the transfer body in `backend/members.go` and `backend/access.go`
- **Cause:** PostgreSQL text refuses NUL and invalid UTF-8 (SQLSTATE 22021), and these inputs reach SQL unchecked. Found while fixing #208, which covered only `?q=` (#179).
- **Done:** one input check in `backend/input.go`: `validText` (valid UTF-8, no NUL) backs `validTitle` (400) and the `?q=` search; `validUsername` (`usernameRE`) answers a name no account can have as an unknown user (404) before any query, in add/remove member, approve/deny access request and transfer, and is the check register and login already used. The WebSocket carries only binary frames. Regression test `TestInvalidTextIsRefused`.
- **Left:** QA and review.

### P-13 One slow sync join holds the join gate
- **Where:** the join gate in `backend/synclimits.go`, the join in `backend/sync.go`
- **Cause:** a join held its whole share of the byte budget (all of it for a document over 64 MiB) and its slot until `SYNC_DONE` was written, and only each frame's write had a timeout, so a client reading slowly held them for as long as it trickled.
- **Done:** joins stream their state in 512 KiB shares (`backend/syncjoin.go`), a quarter of the slots per user. `test: reproduce #225`, `test: reproduce #226`, then one `fix: #225 #226`. The per-join deadline dropped slow clients on an idle pod (#238) and let joins just above its rate hold every slot for minutes (#237); it is replaced by a 10 s slot lease: past it, a join yields its slot to a waiting join and queues again. `test: reproduce #237 #238`, then `fix: #237 #238`.
- **Left:** QA, red-team and review. With k accounts of 8 trickling sockets, a new join waits about k/4 rounds, each the 10 s lease plus the one frame or 64 KiB fragment being written, at most about 20 s (README, "Sync memory"; yielding between fragments is #246, `test: reproduce #246` then `fix: #246`); no limit per address applies to sockets. A snapshot compacted while it streams dropped the client and the retry started over (#247): fixed in PR for #247, #256, #257 (branch `issue-247-snapshot-join`, in review) by pinning a value larger than a piece while it streams; a pin that lapsed while its join waited at the gate is taken again when the join resumes (#357, same PR). #239 (test of a compaction past the joiner's last seq) is open.

### P-14 The sync join budget does not bound memory
- **Where:** `room.join` in `backend/sync.go`
- **Cause:** a join queued its whole state at once, and loading a snapshot copied it two or three times outside the budget.
- **Done:** the writer streams the state in pieces of at most 255 KiB, each reserved with the driver's read buffer. `test: reproduce #226` then `fix: #225 #226`.
- **Left:** QA, red-team and review.

### P-15 Every pod start locks `documents` and `doc_updates` with the schema DDL
- **Where:** `applySchema` in `backend/store.go`, called by `run` in `backend/main.go`; `backend/db/schema.sql`
- **Cause:** every start ran all of `schema.sql`; its `ALTER TABLE`, `DROP/CREATE TRIGGER` and `CREATE INDEX IF NOT EXISTS` lock the tables before checking whether anything changes, so a start waits for open writes and every later write queues behind it. With the HPA on (#176) this would happen at each scale-out, at peak traffic.
- **Done:** `schema_version` holds the version (`-- schema-version: N` in the file) and hash of the last applied `schema.sql`; a start reads it without a lock and skips the file when it records the same version and hash or a newer version, otherwise takes the advisory lock, re-checks, applies and records both. An older file is never applied, so the old pods of a rollout or a rollback neither lock the tables again nor replace newer function bodies (#204). An apply first takes ACCESS EXCLUSIVE on every existing table, so the file's statements wait for nothing (#215). It asks for its first table (the one the last attempt failed on, else the first by name) while it holds none of the app's and waits up to 2 s for it: that wait cannot make anyone a deadlock victim, so it outwaits transactions up to 2 s on the busiest table and cancels a blocking autovacuum after `deadlock_timeout` (#240), as long as `deadlock_timeout` is under 2 s (the PostgreSQL and RDS default is 1 s); with 2 s or more an autovacuum blocks every attempt until it ends (#248). Every later table waits only until less than half of `deadlock_timeout` (499 ms by default; at most 2 s) has passed since that first request, then `NOWAIT`, so a request that waits for the apply finds it holding everything or nothing by the time its deadlock check runs and is not the victim (#220). A failed attempt rolls back, holding nothing, so reads and writes of a table never queue behind one attempt for more than 2 s (#205). It retries after half to all of `deadlock_timeout` when a later table was busy (that pause is kept between 50 ms and 8 s, so above a `deadlock_timeout` of 8 s it is less than half; #248), beginning with that table, and with a 1 s backoff doubling to 8 s when the first table stayed busy for 2 s, until the start (30 s) or `server migrate` (5 min) gives up and exits non-zero. Limits: a request can still be the deadlock victim (a) when it had already waited more than half of `deadlock_timeout` for another transaction when the attempt began and that transaction then waits for a table the apply holds (#241; the app's request paths do not hold a lock that long, so it needs a stalled client or a new path), and (b) in the last 10 s before the start or `migrate` gives up, where later tables wait up to 2 s as before #220, because traffic that always holds `users` and `documents` in both orders leaves no other way through (#240). `server migrate` applies the schema and exits.
- **Left:** QA and review. Running `migrate` as a job before the rollout is #11. A rollback to an image from before #178 runs its file without recording a version; its file equals version 1, so nothing is downgraded today.
