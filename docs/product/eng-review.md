# gstack /plan-eng-review (Refs #330)

## How this was run

| | |
|---|---|
| Skill | `plan-eng-review` from gstack, pinned commit `c4ac0b6`, installed with `scripts/install-skills.sh` |
| Scope gate | Answer **C) a specific path**: the code and docs in `main` at `188403d` (2026-12-17), i.e. `backend/`, `frontend/src/`, `deploy/`, `infra/`, `docs/specs/`. Ali named this target on 2026-12-17. |
| Who ran it | A Claude Code agent on branch `issue-330-gstack-reviews`, following `plan-eng-review/SKILL.md` and `sections/review-sections.md` |
| Limits | **Non-interactive:** where the skill asks the user to choose, the skill's recommendation was taken. Not done: outside-voice second opinion (no Codex), web research. Review-only: the skill says "Do not build features … unless explicitly authorized", so nothing was implemented. |

## System audit

- 72 Go files in `backend/`, 47 of them `_test.go`. 33 frontend test files under `frontend/src`. 3 Playwright specs in `e2e/tests/`.
- CI workflows: `ci.yml`, `quality.yml` (golangci-lint, gocyclo, Semgrep, Gitleaks), `contract.yml` (OpenAPI drift), `ai-evals.yml`, `e2e.yml`, `helm.yml`, `pgbouncer.yml`, `loadtest.yml`, `deploy.yml`, `oncall.yml`.
- `TODO|FIXME|HACK|XXX` outside tests: 0.

## Step 0: scope challenge

The target is a built system, not a plan, so this review checks what exists against the skill's 11 sections. **Mode: HOLD SCOPE** (skill recommendation for review and fix work). No new capability is proposed.

## Architecture

```
 Browser (React + TipTap + Y.Doc + IndexedDB)
    │ HTTPS REST (OpenAPI 3.1)        │ WSS binary sync frames
    ▼                                 ▼
 ALB ─> Traefik x2 ─> Go binary: /api handlers  +  sync rooms (1 per document)
                         │            │                 │  LISTEN/NOTIFY fan-out (#184)
                         │            ▼                 ▼
                         │      PostgreSQL 16 (RDS): users, documents, doc_updates,
                         │      versions, rate_limits, jobs
                         ├──> Gemini (AI actions)   ├──> Telegram Bot API (access requests)
```

Boundaries are clear. The server stores and relays Yjs bytes without decoding them (ADR 0001). PostgreSQL is the only stateful store (ADR 0004).

## Error and rescue map (external calls)

| Codepath | What can go wrong | Rescued? | Action | User sees |
|---|---|---|---|---|
| Gemini call `backend/ai.go` | timeout (10 s, `ai.go:38`) | Y | 2 retries with backoff, then breaker (5 failures, 30 s, `ai.go:45-46`) | AI action fails with 503; editing unaffected (chaos drill 2) |
| | non-JSON answer | Y | `ai: decode answer` error (`ai.go:201-202`) | AI action error |
| | blocked or empty answer | Y | `errAIEmpty` (`ai.go:53`, `204-213`), not counted against the breaker (`ai.go:113`) | AI action error |
| | **truncated answer** (Gemini `finishReason` such as `MAX_TOKENS`) | **N ← GAP** | `finishReason` is not read and no `maxOutputTokens` is set, so partial text is returned as success | A cut-off summary shown as complete. Likelihood **low** (the model's default output limit is large) |
| Telegram call `backend/telegram.go` | timeout, 5xx, 429 | Y | 10 s per try, 2 retries, breaker 5 → 30 s (`telegram.go:5-6`, `26`) | Nothing: the request is accepted with 202 whatever happens (ADR 0011) |
| WebSocket frame | oversized frame | Y | `SetReadLimit(maxCompactFrame)` (`sync.go:997`), 8 MiB (`sync.go:33`) | Socket closed |

## Security and threat model

| Threat | Likelihood | Impact | Mitigated by |
|---|---|---|---|
| Username enumeration by login timing | Low | Low | Dummy bcrypt hash for unknown users (`auth.go:39-42`) |
| Brute force on login and register | Med | Med | Per-IP limits in PostgreSQL (#183), Traefik rate limit (#187) |
| Removed member keeps editing on an open socket | Med | High | Role re-checked on every live write; access changes close sockets on all pods (#185) |
| Secret leak through CI or logs | Low | High | Gitleaks in CI (`quality.yml`), Secrets Manager + OIDC (#44, #296). A `deploy-eks.sh` echo of secret values was found and fixed (#315) |
| Hostile document content | Low | Med | CSP and X-Frame-Options (`backend/static.go`), TipTap schema |

**No new high finding.**

## Performance

- The main bottleneck found at 10K (owner-row lock per keystroke) has a merged fix (#180), but **the 10K rerun after it is not in `docs/load-testing/REPORT.md`**. The fix is unproven under load.
- The pool default is 10 connections per pod (`backend/pool.go:15`). REPORT shows that raising the pool made the 10K run worse (306 → 2,212 ms), so it was left as is.
- Memory: 180 MiB at 1,750 sessions in one process. Bounds come from #182, and the per-pod limit is 256 MiB.

## Observability

- Traces (#117, #381), JSON logs with `trace_id` and `user_id` (#114), RED dashboards (#115), phone alerts with AI diagnosis (#70, #71), canary (#369).
- **Gap:** the on-call diagnosis has no app log evidence: "Logs unavailable: not configured" (**#370**, open).

## Deployment

- Forward-only migrations as a pre-deploy Job (#295). Rollback on a failed rollout (`scripts/deploy-eks.sh`).
- **Gap:** no Terraform plan preview on PRs (**#342**, open), so infrastructure changes are reviewed without their plan.
- **Gap:** 1-day backups and no restore drill (`infra/environments/prod/main.tf:336`, **#343**, open).

## Tests

The test pyramid is the right shape: many Go unit and integration tests (47 files, `go test -race`), 33 frontend test files, 3 E2E specs.

| Behaviour | Test exists? | Gap |
|---|---|---|
| Gemini resilience (timeout, retry, breaker) | Yes, fake server (ADR 0010) | No case for a truncated answer (see the error map) |
| Cross-pod sync and close | Yes (#184, #185) | Production still runs 1 replica (#189), so these are not exercised in prod |
| 10K load after #180 | No rerun | Rerun `local-10k-b2` (REPORT, bottleneck 1) |

## Findings

| # | Severity | Finding | Where | Tracked |
|---|---|---|---|---|
| E1 | Low | Truncated Gemini answer returned as success | `backend/ai.go:198-215` | **not filed** |
| E2 | Med | 10K rerun after the #180 fix missing; the scaling claim is unproven | `docs/load-testing/REPORT.md`, bottleneck 1 | #346 (partly) |
| E3 | Med | No app logs in the on-call diagnosis | — | #370 |
| E4 | Med | No restore drill, 1-day backups | `infra/environments/prod/main.tf:336` | #343 |
| E5 | Low | No Terraform plan previews | — | #342 |
| E6 | Med | 1 replica in prod | `deploy/helm/collab-editor/values.yaml:14` | #189 |

## What changed because of the pushback

**Nothing was changed by this review.** It is review-only, and it ran at the deadline.

- E3–E6 are already tracked by open issues (#370, #343, #342, #189).
- E2 is partly covered by #346.
- E1 is a new finding. It was **not filed** as an issue and **not fixed**; both need the team's approval. The fix would read `finishReason` in `geminiText` and treat anything other than `STOP` as an error, with a fake-server test.

Status: **DONE_WITH_CONCERNS**.
