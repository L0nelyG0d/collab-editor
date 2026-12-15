# Skills inventory

Course requirement §2.2: 10+ open-source skills from GitHub and 2–3 custom skills, each with source, purpose and evidence of real usage (#262).

**Install the open-source skills:** `scripts/install-skills.sh`. It reads `.agents/skills/external.json`, fetches each source at its pinned commit and copies the skills into `.agents/skills/`. Those folders are git-ignored (`.agents/skills/.gitignore`), so third-party files are never committed here. Codex loads repository skills from `.agents/skills/`; for Claude Code run `SKILLS_DIR=.claude/skills scripts/install-skills.sh` (`.claude/` is git-ignored). The gstack skills need gstack's own setup for browser features ([install](https://github.com/garrytan/gstack#install)).

**Evidence rule:** a skill counts as used only when a PR, issue comment or file shows it. Until then the row says "not yet". When you use a skill, add the link in the same PR.

## Custom skills (this repository)

| Skill | Purpose | Evidence |
|---|---|---|
| [`red-team-review`](../../.agents/skills/red-team-review/SKILL.md) | Adversarial review of a PR after QA PASS: maps the diff to the app's invariants (authorization, roles, SQL binding, rendering, sync, limits) and files findings | Added in #53 and #69. Red-team verdicts on [#157](https://github.com/L0nelyG0d/collab-editor/issues/157), [#160](https://github.com/L0nelyG0d/collab-editor/issues/160), [#222](https://github.com/L0nelyG0d/collab-editor/issues/222) |
| [`qa-regression-proof`](../../.agents/skills/qa-regression-proof/SKILL.md) | QA of an issue branch: each new test red on the old code and green on the branch, scope, `known-skips.txt`, schema version, freshness and CI, then the verdict | Written in #262 from the QA practice already in use, e.g. the QA verdicts on [#157](https://github.com/L0nelyG0d/collab-editor/issues/157) and [#227](https://github.com/L0nelyG0d/collab-editor/issues/227). Skill itself: not yet invoked |
| [`oncall-triage`](../../.agents/skills/oncall-triage/SKILL.md) | Read-only triage of a production page (down, latency, 5xx): metrics, suspect deploy, cluster and database evidence, proposed action, bug issue | Written in #262 from `_docs/alerts.md` and the responder rules (`infra/lambda/oncall/src/diagnose.py`). Skill itself: not yet invoked; due in the failure drill (§3.6) |

## Open-source skills from GitHub

Sources: [anthropics/skills](https://github.com/anthropics/skills) at `c82f95b` (Apache-2.0) and [garrytan/gstack](https://github.com/garrytan/gstack) at `c4ac0b6` (MIT).

| # | Skill | Source | Purpose here | Evidence |
|---:|---|---|---|---|
| 1 | `frontend-design` | [anthropics/skills/skills/frontend-design](https://github.com/anthropics/skills/tree/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/frontend-design) | Visual direction of the UI | `_docs/DESIGN.md`: "Direction from the frontend-design skill (user decision 2026-12-05)" |
| 2 | `webapp-testing` | [anthropics/skills/skills/webapp-testing](https://github.com/anthropics/skills/tree/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/webapp-testing) | Playwright checks of the running app (E2E, #9) | not yet |
| 3 | `skill-creator` | [anthropics/skills/skills/skill-creator](https://github.com/anthropics/skills/tree/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/skill-creator) | Writing and evaluating the custom skills above | not yet |
| 4 | `doc-coauthoring` | [anthropics/skills/skills/doc-coauthoring](https://github.com/anthropics/skills/tree/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/doc-coauthoring) | Specs and `docs/` write-ups | not yet |
| 5 | `pdf` | [anthropics/skills/skills/pdf](https://github.com/anthropics/skills/tree/c82f95bc9d46711013adb11f692bcd915f559ce0/skills/pdf) | `presentation/final_presentation.pdf` | not yet |
| 6 | `office-hours` | [gstack/office-hours](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/office-hours) | Product and demand validation (§1.2) | not yet |
| 7 | `spec` | [gstack/spec](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/spec) | Turning a request into an issue with acceptance criteria | not yet |
| 8 | `review` | [gstack/review](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/review) | Pre-merge diff review (code reviewer role) | not yet |
| 9 | `qa` | [gstack/qa](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/qa) | Browser QA of the running app | not yet |
| 10 | `test-audit` | [gstack/test-audit](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/test-audit) | Finding low-value or duplicate tests | not yet |
| 11 | `ci-audit` | [gstack/ci-audit](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/ci-audit) | CI speed and runner cost | not yet |
| 12 | `document-release` | [gstack/document-release](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/document-release) | Updating docs after a merge | not yet |
| 13 | `retro` | [gstack/retro](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/retro) | Sprint retrospective for `presentation/dev-info.md` | not yet |
| 14 | `diagram` | [gstack/diagram](https://github.com/garrytan/gstack/tree/c4ac0b61147bd2e93e478c548659531d586106ed/diagram) | Architecture and infrastructure diagrams for the README and the defense | not yet |
