# gstack /plan-ceo-review (Refs #330)

## How this was run

| | |
|---|---|
| Skill | `plan-ceo-review` from gstack, pinned commit `c4ac0b6` (`.agents/skills/external.json`), installed with `scripts/install-skills.sh` |
| Start | `bin/gstack-skill-start --skill plan-ceo-review --model claude`: `SKILL_START_PROTO: 1`, `SESSION_KIND: interactive`, `QUESTION_TUNING: false` |
| Target | The product as it is in `main` at `188403d` (2026-12-17): `docs/specs/PRD.md`, `docs/product/` (15 interviews, teardown, kill/pivot criteria, growth loop, unit economics) and the code. Ali asked for this run on 2026-12-17. |
| Who ran it | A Claude Code agent on branch `issue-330-gstack-reviews`, following `plan-ceo-review/SKILL.md` and `sections/review-sections.md` |
| Limits | The skill asks the founder to choose at its gates (0D approach, 0E mode, each scope change). This run was **non-interactive**: at each gate it took **the skill's own recommendation**, and each such choice is marked below. Not done: web research and the outside-voice second opinion (no Aside or Codex here), and `gstack-ceo-mode-handoff` logging. Sections 2 and 4–8 (error map, data flow, code quality, tests, performance, observability) are reviewed in [`eng-review.md`](eng-review.md) and are not repeated here. |

## Pre-review system audit

- `git log --oneline -30`: the last merges are product and presentation docs (#387 interviews, #390 teardown, #389 deck).
- `grep TODO|FIXME|HACK|XXX` in `backend/` and `frontend/src` (tests excluded): **0 hits**.
- No `/office-hours` design doc in the gstack state. The repository copy is [`office-hours.md`](office-hours.md), a memo session.

## Step 0A: premise challenge

| Premise | Claim | Receipt | Verdict |
|---|---|---|---|
| P1 | Students who co-write documents lose work or overwrite each other | `cusdev-synthesis.md:21`: 5 of 15 lost or reconciled changes; 4 of 15 had formatting break | **supported**, but small: 5–40+ min per incident |
| P2 | They would switch from a free incumbent | `cusdev-synthesis.md:34`: "Not validated yet: anyone choosing our editor over Google Docs" | **unverified** |
| P3 | Someone pays | `cusdev-synthesis.md:24`: 0 of 15 pay themselves | **contradicted for students**; teams and universities untested (`kill-pivot-criteria.md:14`) |
| P4 | The product handles 100K users | `docs/load-testing/REPORT.md:44`: 10K local failed, ACK p95 306 > 300 ms; 25K–100K extrapolated only | **unverified** above 5K |

`unverified=2` (P2, P4).

**Real problem.** The engineering is far ahead of the demand evidence. The product answers the pains the interviews found: versions, live co-editing, a visible "Saved" offline, access requests (`cusdev-synthesis.md:33`). But nothing shows anyone choosing it over Google Docs, which is free and which 7 of 15 interviewees already use (`competitive-teardown.md:9`).

**Do-nothing cost.** Without the 15 test sessions, gate G1 in `kill-pivot-criteria.md` cannot be decided by 2026-12-31. The project would end as a well-run system with no proven user.

## Step 0B: existing code leverage

Every part of the next step already has code; nothing needs to be rebuilt.

| Next-step need | Already exists |
|---|---|
| Put a real course document in front of a team | Live co-editing, sharing, access requests (`docs/specs/PRD.md`, scope table) |
| Measure "did they come back" | Structured JSON logs with `user_id` (#114), Grafana dashboards (#115). No product-analytics events yet |
| Growth loop (share → request → new author) | Built, **not measured** (`growth-loop.md:3`) |

## Step 0C: dream state

```
  CURRENT STATE                   THIS PLAN (next 2 weeks)          12-MONTH IDEAL
  Live product, 15 interviews,    15 test sessions on real          A team or university
  0 users, 0 payers, growth  ---> course documents; measure    ---> plan that pays; the
  loop built but unmeasured       return visits and loop steps      loop brings new authors
```

## Step 0E: mode

**HOLD SCOPE.** This is the skill's recommendation; no founder chose it. The plan validates existing capability rather than adding any. SELECTIVE EXPANSION would invite new features, and the evidence says features are not the constraint.

## Review sections (CEO lens)

### 1. Architecture: single points of failure

```
  Browser ──WSS──> ALB ──> Traefik x2 ──> app pod x1 ──> RDS db.t4g.micro (single-AZ)
                                                              ▲
                                     dev namespace ───────────┘ (same instance)
```

- **One app replica in prod:** `deploy/helm/collab-editor/values.yaml:14` sets `replicaCount: 1`. Cross-pod sync is merged; turning on replicas is #189.
- **Single-AZ database shared by prod and dev:** `infra/environments/prod/main.tf:319` sets `multi_az = false`; one instance for both (`docs/infra/RUNBOOKS.md:63`).
- **1-day backups, no restore drill:** `infra/environments/prod/main.tf:336` sets `backup_retention_period = 1`, a Free Plan limit (`main.tf:334`). The restore drill is #343.

These risks are acceptable for a test with 15 students. For a paid team or university plan, each one is a blocker.

### 3. Security (business view)

Existing work already covers the risky surfaces: no anonymous document access, the role re-checked on every live write (#185), rate limits (#183), secrets in Secrets Manager and GitHub OIDC (#44, #296). **No new finding at CEO level.**

### 9. Deployment and rollout

A failed rollout rolls back automatically (`scripts/deploy-eks.sh`, `helm --rollback-on-failure`), and prod needs a human approval. **No finding.**

### 10. Long-term trajectory

- **Reversibility 4/5.** The data lives in PostgreSQL and the server never decodes Yjs (ADR 0001), so changing the editor UI does not touch stored data.
- **Debt:** extrapolated 25K–100K numbers (#346) and an infrastructure shaped by the Free Plan (single AZ, 1-day backups). Neither matters before there is a payer.

### 11. Design and UX

The design follows a deliberate system (`_docs/DESIGN.md`, "many inks"). The deep pass is in [`design-review.md`](design-review.md).

## Findings and decisions

| # | Finding | Decision (skill recommendation, HOLD SCOPE) |
|---|---|---|
| C1 | Demand is the bottleneck, not features (P2, P3) | No new features until the 15 test sessions run (`kill-pivot-criteria.md`, G1) |
| C2 | The growth loop has no measurement | Count the loop steps (share, request, approve, new document) before claiming a loop. Filed as **#399**: metric definitions in [growth-loop.md](growth-loop.md), assumption marked "not verified" in `docs/specs/PRD.md` |
| C3 | Paying segments (teams, universities) need what the infrastructure lacks today: replicas, a restore drill | Treat #189 and #343 as preconditions of any paid pilot |
| C4 | Scale claims above 5K are extrapolated | Keep presenting them as extrapolations, as `presentation/` already does; real runs stay in #346 |

## What changed because of the pushback

**Nothing in code or scope.** The review ran at the deadline and is review-only.

- C1 matches a decision the team had already recorded in `kill-pivot-criteria.md` ("Decisions already forced by the evidence").
- C3 and C4 point to issues that already exist (#189, #343, #346).
- C2 was filed as #399. Its metric definitions are in [growth-loop.md](growth-loop.md); 4 of the 6 metrics need code changes before they can be counted.

```
REALITY: premise-table finding unverified=2 (P2, P4) docs/product/cusdev-synthesis.md:34
REALITY: already-done pass test sessions and loop metrics are not in main docs/product/growth-loop.md:3
REALITY: surface-check n/a the plan names no CLI command or route docs/specs/PRD.md:1
REALITY: binding-decisions pass kill/pivot decisions respected docs/product/kill-pivot-criteria.md:14
REALITY: numbers pass every number cited from the interviews or REPORT [measured] docs/load-testing/REPORT.md:44
REALITY: deferred-asks finding #189 #343 #346 still open infra/environments/prod/main.tf:336
REALITY: pr-count pass one PR docs/product/ceo-review.md:1
```

Status: **DONE_WITH_CONCERNS**. The skill's recommendations decided the gates, not founders.
