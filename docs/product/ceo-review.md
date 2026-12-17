# gstack /plan-ceo-review (Refs #330): not run

**Status on 2026-12-17: not run. This file holds no review content.**

| | |
|---|---|
| Skill | `plan-ceo-review` from gstack, pinned commit `c4ac0b6`, installed with `scripts/install-skills.sh` |
| Available? | Yes: installed, and `bin/gstack-skill-start` works (`SKILL_START_PROTO: 1`) |
| Why not run | The skill reviews a **plan**. Its Step 0 needs the founder at several gates: premise challenge (0A), a mode choice (0E: expansion, selective, hold or reduction) and approval of every scope change, asked one question at a time. No founder took part in the deadline session, and the skill says "Approval is required for each scope change". A run without those answers would be an imitation. |
| Input it needs | A product plan to review. The only one in the repository is `docs/specs/PRD.md`. The draft decision memo in `docs/product/office-hours.md` is the natural next input once the founders approve it. |

## How to run it

1. `scripts/install-skills.sh` (installs into `.agents/skills/gstack`; for Claude Code: `SKILLS_DIR=.claude/skills scripts/install-skills.sh`).
2. In a session with a founder present: `/plan-ceo-review` on `docs/specs/PRD.md` together with the approved office-hours memo.
3. Save the review here, replacing this file.
