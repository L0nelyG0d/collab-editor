# Development: summary sheet (Part 2)

This sheet shows how the app was built and what each requirement of Part 2 has as evidence, as of 2026-12-17. It is for grading reference and is not part of the 7-minute talk.

## Application architecture

```mermaid
flowchart LR
    subgraph Browser
      E[TipTap editor] <--> Y[Y.Doc / Yjs CRDT]
      Y <--> I[(IndexedDB<br/>offline copy)]
      Y <--> CP[CollabProvider]
    end
    CP <-->|binary WebSocket frames| R[Go: room per document]
    UI[React pages] -->|REST, OpenAPI 3.1| A[Go: /api handlers]
    A --> DB[(PostgreSQL)]
    R -->|update log, snapshots| DB
    R <-. LISTEN/NOTIFY fan-out .-> R2[rooms on other pods]
    A -->|AI actions| GEM[Gemini API]
    A -->|access requests| TGB[Telegram Bot API]
    W[job workers] <--> DB
```

The server never decodes Yjs: it stores and relays bytes (ADR 0001). Live writes re-check the writer's role in the same statement. Access changes close sockets on every pod (#185, PR #368).

## How we work: the AI-native pipeline

```mermaid
flowchart LR
    I[GitHub issue<br/>labelled] --> PM[PM / spec<br/>acceptance criteria]
    PM --> ENG[Engineer agent<br/>branch issue-N]
    ENG -->|bug: test: reproduce #N<br/>then fix: #N| QA[QA agent]
    QA -->|FAIL| ENG
    QA -->|PASS| RT[Red-team agent]
    RT --> REV[Code reviewer agent]
    REV -->|APPROVE + merge| CI[CI gates]
    CI --> DEV[Deploy dev] --> GATE{Human approval} --> PROD[Deploy prod]
```

The roles are Claude Code subagents. Their rules are in `_docs/team/*.md` and the lifecycle is in `_docs/process.md`. There were 168 closed issues and 141 merged PRs by 2026-12-17. Every change comes from a labelled issue.

## Requirement checklist

✅ done with evidence · ⚠️ partly done · ❌ not done

| Req. | Item | Status | Evidence |
|---|---|:-:|---|
| §2.1 | Specs: PRD, architecture, data model | ✅ | `docs/specs/`, #268 |
| §2.1 | OpenAPI 3.1 as the contract; CI fails on drift | ✅ | `docs/specs/openapi.yaml`, `.github/workflows/contract.yml`, #51 |
| §2.1 | Context harness (AGENTS.md, CLAUDE.md) and ADRs | ✅ | `AGENTS.md`, `_docs/`, 11 ADRs in `docs/adr/` |
| §2.1 | Bounded, self-verifying loop | ✅ | `_docs/process.md` (QA FAIL returns work, escalation after 2 rounds) |
| §2.2 | 10+ GitHub skills, used | ⚠️ | 14 listed in `docs/agents/SKILLS_INVENTORY.md`; only `frontend-design` has usage evidence |
| §2.2 | 2–3 custom skills | ✅ | `.agents/skills/red-team-review`, `qa-regression-proof`, `oncall-triage` |
| §2.3 | Managed orchestrator with state graph, budgets, run logs | ❌ | #337 open. Roles run as subagents without a persisted graph runner |
| §2.4 | Phone text/voice → dev deploy | ❌ | #338 open |
| §2.4 | Prod outage alert to phone + AI on-call | ✅ | #70, #71; paged in 70 s and 89 s in the drills (#369) |
| §2.5 | External API 1: Gemini (timeouts, retries, breaker, fake-server tests) | ✅ | #264, ADR 0010 |
| §2.5 | External API 2: Telegram access-request notifications | ✅ | #339, PR #374, ADR 0011 |
| §2.5 | External API 3: Resend email invitations | ❌ | #340 open (provider chosen) |
| §2.6 | Configurable load suite (k6 + browser), personas, tiers | ✅ | `docs/load-testing/`, #175, #202 |
| §2.6 | Real runs for all 7 tiers | ⚠️ | Measured locally up to 10K; 25K–100K are extrapolated. AWS runs are #346 |
| §2.7 | Zero-drift contract gates | ✅ | #51 |
| §2.7 | Red-team QA subagent | ✅ | #53; `red-team-review` skill |
| §2.7 | TDD bug-to-regression loop | ✅ | #52; `test: reproduce #N` before `fix: #N` in the history |
| §2.7 | AI agent FinOps dashboard | ✅ | #54, `tools/finops-dashboard/` |
| §2.7 | Anti-slop gates (lint, gocyclo, dead code, Gitleaks, Semgrep) | ✅ | #50, `.github/workflows/quality.yml` |
| §2.7 | Deterministic evals for AI features | ✅ | #55, `evals/`, `.github/workflows/ai-evals.yml` |

## Load testing (from `docs/load-testing/REPORT.md`)

| Tier | VUs browser + protocol | API p95 | Errors HTTP / socket | Result |
|---|---|---:|---|---|
| 1K (local) | 2 + 175 | 2.8 ms | 0 % / 0 % | pass |
| 5K (local) | 5 + 859 | 11.4 ms | 0 % / 0 % | pass |
| 10K (local, 2 browsers) | 2 + 1,746 | 180.7 ms | 0 % / 0.02 % | fail: ACK p95 306 > 300 ms |
| 25K–100K | planned 4,187–16,717 | — | — | not run (extrapolated: 2–7 pods) |

Bottleneck #1 at 10K: every keystroke locked the document owner's row and summed their storage. A larger pool made it worse (ACK p95 306 → 2,212 ms), so that change was rejected. A diagnostic run with the rooms spread over 34 owners passed: ACK p95 306 → 63 ms. The code fix (O(1) storage check, #180) is merged, but the REPORT has no 10K rerun after it yet.

## Not done yet

- #337 orchestrator and #338 phone-to-dev: the pipeline above runs as subagents but has no persisted graph runner.
- #340: the third external API.
- #346: real AWS runs for 25K–100K.
- Usage evidence for most open-source skills.
