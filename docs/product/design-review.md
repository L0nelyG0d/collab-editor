# gstack /design-review (Refs #330): not run

**Status on 2026-12-17: not run. This file holds no review content.**

| | |
|---|---|
| Skill | `design-review` (and `plan-design-review`) from gstack, pinned commit `c4ac0b6`, installed with `scripts/install-skills.sh` |
| Available? | Partly. The skill is installed, but its live-site audit needs gstack's browser (`browse/dist` is not built; gstack's own `./setup` was not run in this session). |
| Why not run | 1) `/design-review` fixes what it finds and commits "each design fix" in its own atomic commit. The project rule is that design changes need the user's approval first (`_docs/AGENTS.md`: "For design questions, consult the user before changing anything"). 2) The browser it uses is not set up. 3) `plan-design-review` rates a plan through questions to the founder, one at a time, and no founder took part. |
| What exists instead | `_docs/DESIGN.md` (design direction chosen with the `frontend-design` skill on 2026-12-05). This is not this skill's output. |

## How to run it

1. Install as in `ceo-review.md`, then run gstack's `./setup` in `.agents/skills/gstack` to build its browser.
2. With a founder present, run `/design-review` against https://collabeditor.com in **report-only** mode. Every fix it proposes goes to the user for approval before any commit.
3. Save the report here, replacing this file.
