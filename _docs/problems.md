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
| P-05 | P1 | The deploy role and the dev database user can reach production | #44, #11 | blocked: the user approves the Terraform plan in #44 | draft PR #45, `issue-44-separate-dev-prod` (contains PR #42) |
| P-06 | P2 | Log out deletes unsynced edits of closed documents | #32 | in review | `issue-32-logout-unsynced`, PR #83 (replaces PR #39); review fixes for #87 (mark kept until the local copy loaded), #95 (never cleared while read-only) and #96 (cleared without the local copy when this session set it) |
| P-07 | P2 | No storage limits per user | #33 | in review | PR #41, `issue-33-storage-limits` |
| P-08 | P2 | Members can forge cursor and comment names, or store broken Yjs data | #46 (Q3, Q4, Q5 in `questions.md`) | blocked: protocol decision | - |
| P-10 | P2 | Saved versions cannot be deleted: at 50, saving and restoring stop | #43 | open, postponed by the user | - |
| P-09 | P3 | README and deployment docs are behind the code | #16, #11 | open | - |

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

### P-05 The deploy role and the dev database user can reach production
- **Where:** `infra/environments/prod/oidc.tf`, `deploy/k8s/deployer-rbac.yaml`, `scripts/deploy-eks.sh`
- **Effect:** one IAM role serves dev and prod, so only GitHub's approval protects prod. Dev pods hold the RDS master user.
- **Done:** the deploy stops if dev would use the prod database URL (PR #42).
- **Cost:** none needed. IAM roles, RBAC and a second database user run on the existing cluster and RDS instance; the estimate is in #11.
- **Prepared, not applied:** two roles, rights per namespace, the `collab_dev` user. Plan: 6 to add, 3 to change, 0 to destroy.
- **Left:** approval, then the steps listed in #44. Do not merge PR #45 before the apply. The repository owner restricts the `production` environment to `main` and forbids self-review.

### P-06 Log out deletes unsynced edits of closed documents
- **Where:** `logout` in `frontend/src/auth/AuthContext.tsx`; only an open `EditorPage` registers a guard
- **Done:** unsynced documents are noted in `localStorage`; log out asks before clearing, online too.
- **Left:** QA (including a real browser) and review.

### P-07 No storage limits per user
- **Where:** `saveVersion` in `backend/versions.go`, `createDocument` and `duplicateDocument` in `backend/documents.go`
- **Decision (2026-12-10):** temporary, configurable: 100 documents per user, 50 versions per document, plus a limit on total storage. To be reviewed later.
- **Done:** the limits through environment variables and Helm values, 200 MB per owner as the proposed total, live edits included.
- **Left:** QA and review. The user confirmed 200 MB for now. The number of accounts is not limited, so many accounts together can still fill the database.

### P-08 Forged names and broken Yjs data
- **Where:** `readLoop` in `backend/sync.go` (relays awareness unread), `frontend/src/collab/comments.ts`
- **Now:** editors are trusted; the client protects only the user's own entry. A fix makes the server read Yjs or awareness, which changes the architecture.

### P-10 Saved versions cannot be deleted
- **Where:** `backend/versions.go` has no delete; `restore` in `frontend/src/pages/EditorPage.tsx` saves a version first
- **Now:** after #33 the message suggests making a copy, which starts without versions.
- **Left:** everything in #43. Start only after #33 is merged and the user resumes it.

### P-09 Docs behind the code
- README says the AWS architecture is pending and leaves out link access, trash and the toolbar. `questions.md` Q1 also says pending. `_docs/deploy.md` is in PR #42. `plan.md` names the accent `#2563eb`, `DESIGN.md` `#2142C4`.
- **Left:** README and `plan.md` in #16.

## Solved

Move the row here with the merge commit; delete it after the next full check.

| ID | Problem | Issue | Solved in |
|---|---|---|---|
