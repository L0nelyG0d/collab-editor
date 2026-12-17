# PRD: collab-editor

Version 1.0 · checked against `main` on 2026-12-14 · owner: team (Damir Bakhtiyarov, Ali Beisembek, Yelkhan)

## 1. Problem

Small teams write documents together: course reports, specs, meeting notes. When two people edit at the same time without a shared editor, they send files back and forth, overwrite each other's changes and lose work whenever the connection drops. collab-editor is a web editor where several people write the same document at the same time, see each other's cursors, keep writing offline and never lose an acknowledged change.

Who has this problem, how often and what they use today is validated in `docs/product/`, not here.

Validation trail (gstack, #330): [office-hours](../product/office-hours.md), [CEO review](../product/ceo-review.md), [engineering review](../product/eng-review.md), [design review](../product/design-review.md). Customer interviews (#331): [script](../product/cusdev-script.md), [log](../product/cusdev-log.md), [synthesis](../product/cusdev-synthesis.md).

## 2. Users and roles

| Role | Can |
|---|---|
| Signed-out visitor | Register, sign in. No anonymous access to documents |
| Viewer | Read, export, print, make a copy |
| Editor | Everything a viewer can, plus edit, rename, comment, save and restore versions, delete the versions they saved, use AI actions |
| Owner | Everything an editor can, plus share, set link access, handle access requests, transfer ownership, delete any version, move to trash, restore, delete for good |

A role comes from ownership, membership or link access; the most permissive one applies ([`_docs/plan.md`](../../_docs/plan.md), Rules). Editors are trusted (see [ADR-0005](../adr/0005-trusted-editors.md)).

## 3. Goals

1. Real-time co-editing: an edit appears for the other people in the document without a reload, with each person's cursor and name.
2. No lost work: an edit shown as saved is stored; offline edits are kept on the device and merged when the connection returns.
3. Sharing like a shared drive: invite by username with a role, open by link for signed-in users, request access, transfer ownership.
   *Not verified (#399):* that sharing turns invited co-authors into new authors (the growth loop). The loop is built but not measured, the 15 interviews do not test it, and most of its steps cannot be counted from today's tables. See [growth-loop.md](../product/growth-loop.md), "Unverified assumption" and "Loop metrics", and finding C2 in [ceo-review.md](../product/ceo-review.md).
4. Safe to run in production: every change goes through CI and review, outages page the team within about two minutes, and a bad deploy rolls back.

## 4. Scope

### In scope (built)

| Area | Features | Issues |
|---|---|---|
| Accounts | Register, sign in, sign out; session cookie of 7 days; limits on login and register attempts | #3, #36, #183 |
| Documents | Create, rename, list with search and paging, duplicate, trash and restore, delete for good after 30 days | #4, #19, #179 |
| Co-editing | Live edits and cursors over WebSocket (Yjs CRDT); formatting toolbar; comments | #6, #7, #15, #17 |
| Sharing | Members with roles, link access, access requests, ownership transfer | #10, #18 |
| History | Named versions: save, preview, restore, delete | #14, #43 |
| Offline | Local copy per document, app shell (PWA), warning before sign-out deletes unsynced edits | #12, #39, #88–#90 |
| Export | Markdown and HTML download, print | #19 |
| AI actions (in review, PR #265) | Summarize or improve text through Gemini (backend first; the editor button follows) | #264 |
| Limits | 100 documents, 50 versions per document and 200 MB per owner; 1,000 memberships per user (configurable) | #41, #207 |

### Out of scope

Images and file uploads, folders, anonymous (signed-out) access, email, password reset ([`_docs/plan.md`](../../_docs/plan.md), What it is). Running sync rooms on several pods at once is planned work (#184, #185, #189), not a shipped feature.

## 5. Non-functional requirements

| Requirement | Target | Where it is checked |
|---|---|---|
| Availability alert | Production down or 5xx above threshold pages Telegram in under 2 minutes | `_docs/alerts.md`, alarms in `infra/environments/prod/alerts.tf` |
| Latency | ALB p95 response time under 1 s (alarm when above in 3 of 5 minutes) | `collab-editor-prod-latency-p95` |
| Durability | An acknowledged edit is committed to PostgreSQL before the ACK | sync tests (`backend/sync_test.go`) |
| Security | No secrets in the repo; CSRF guard on writes; per-request role checks; no 403 that reveals a document exists | gitleaks, Semgrep, handler tests, red-team review |
| Scale | Load-test tiers from 1K to 100K users | `docs/load-testing/` (#175, #194, #202); the capacity plan is #176 |
| Quality gates | Lint complexity ≤ 15, no new dead code, contract drift fails CI | `.github/workflows/quality.yml`, `contract.yml` |

## 6. Release state

Production runs on AWS EKS in `ap-southeast-2` with one app replica behind an ALB, plain HTTP on the ALB address until the `.kz` domain and TLS are done (#11). Each merge to `main` deploys to dev; production needs a person's approval.

## Change log

- 1.0 (#268): first version, from `_docs/plan.md`, `_docs/e2e.md` and the closed issues.
