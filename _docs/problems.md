# Problems

The team's register of real defects and unfinished work. Optional ideas belong in `updates.md`. GitHub issues hold the full description and the handoff comments; this file is the short overview. How to use it: `process.md`, "Teamwork and handoff" and the Handoff Protocol.

**Before starting:** read the newest copy (`git fetch && git show origin/main:_docs/problems.md`), then check the issue's comments and `git branch -r`, because a claim shows there first.

- Priority: **P1** data loss, security or a blocked release; **P2** a real defect with limited effect; **P3** minor
- Status: `open`, `in progress`, `handoff` (free to continue now, see the last issue comment), `in review` (waits for QA or the reviewer), `blocked`, `solved`

Last full check: 2026-12-10, `main` at `f95e0d8`.

## Overview

| ID | Priority | Problem | Issue | Status | Held by / branch |
|---|---|---|---|---|---|
| P-01 | P1 | Login limits are shared by all users in production | #30 | in review, then a live check | `issue-30-trusted-proxies` (replaces PR #36) |
| P-02 | P1 | Compaction can delete updates while two pods overlap | #31 | in review | PR #37, `issue-31-compaction-overlap` |
| P-03 | P1 | The public endpoint is plain HTTP: **for testing only** | #11 | postponed by the user (2026-12-10) | - |
| P-04 | P1 | No browser tests on `main` | #9 | in review | PR #38, `issue-9-e2e` |
| P-06 | P2 | Log out deletes unsynced edits of closed documents | #32 | in review | `issue-32-logout-unsynced`, PR #83 (replaces PR #39); review fixes for #87 (mark kept until the local copy loaded), #95 (never cleared while read-only) and #96 (cleared without the local copy when this session set it) |
| P-07 | P2 | No storage limits per user | #33 | in review | PR #41, `issue-33-storage-limits` |
| P-09 | P3 | README and deployment docs are behind the code | #16, #11 | open | - |
| P-11 | P3 | RDS PostgreSQL logs are not exported to CloudWatch | #141 | in review, then owner plan approval and live verification | `issue-141-rds-logs` |
| P-12 | P3 | Titles and usernames with a NUL byte or invalid UTF-8 answer 500 | #214 | open | - |
| P-13 | P1 | One slow sync join holds the join gate, so no document opens on the pod | #225 | in review | `issue-182-sync-memory`, PR #219 |
| P-14 | P2 | The sync join budget does not bound memory for large logs or snapshots | #226 | in review | `issue-182-sync-memory`, PR #219 |

## Details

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
- **Where:** `values-prod.yaml` (`appEnv: development`), `PROD_URL` in `deploy.yml`. Terraform already has the HTTPS listener and certificate, enabled by `domain_name`.
- **Effect:** passwords and session cookies travel unencrypted.
- **Left, when resumed:** register the domain, set `domain_name` and `route53_zone_id`, apply after approval, set `appEnv: production` and the ingress host, update `PROD_URL`.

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
- **Where:** `validTitle` in `backend/documents.go`; the `{username}` path values and the transfer body in `backend/members.go` and `backend/access.go`
- **Cause:** PostgreSQL text refuses NUL and invalid UTF-8 (SQLSTATE 22021), and these inputs reach SQL unchecked. Found while fixing #208, which covered only `?q=` (#179).
- **Left:** everything: 400 for such a title, "not found" for such a username, with regression tests.

### P-13 One slow sync join holds the join gate
- **Where:** the join gate in `backend/synclimits.go`, the join in `backend/sync.go`
- **Cause:** a join held its whole share of the byte budget (all of it for a document over 64 MiB) and its slot until `SYNC_DONE` was written, and only each frame's write had a timeout, so a client reading slowly held them for as long as it trickled.
- **Done:** joins stream their state in 512 KiB shares (`backend/syncjoin.go`), a quarter of the slots per user. `test: reproduce #225`, `test: reproduce #226`, then one `fix: #225 #226`. The per-join deadline dropped slow clients on an idle pod (#238) and let joins just above its rate hold every slot for minutes (#237); it is replaced by a 10 s slot lease: past it, a join yields its slot to a waiting join and queues again. `test: reproduce #237 #238`, then `fix: #237 #238`.
- **Left:** QA, red-team and review. With k accounts of 8 trickling sockets, a new join waits about k/4 rounds of 10 s (README, "Sync memory"); no limit per address applies to sockets. #239 (test of a compaction past the joiner's last seq) is open.

### P-14 The sync join budget does not bound memory
- **Where:** `room.join` in `backend/sync.go`
- **Cause:** a join queued its whole state at once, and loading a snapshot copied it two or three times outside the budget.
- **Done:** the writer streams the state in pieces of at most 255 KiB, each reserved with the driver's read buffer. `test: reproduce #226` then `fix: #225 #226`.
- **Left:** QA, red-team and review.

## Solved

Move the row here with the merge commit; delete it after the next full check.

| ID | Problem | Issue | Solved in |
|---|---|---|---|
| P-05 | The deploy role and the dev database user can reach production | #44, #11 | PR #45, `3b4a991`: two deploy roles, rights per namespace, dev user `collab_dev`; applied and checked 2026-12-11 |
| P-08 | Members can forge cursor and comment names, or store broken Yjs data | #46 | #46, decision 2026-12-11 |
| P-10 | Saved versions cannot be deleted: at 50, saving and restoring stop | #43 | PR #103, `967df52`: owner deletes any version, an editor their own; follow-up flakiness in #111 |
