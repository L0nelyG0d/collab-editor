# Kill / pivot criteria (Refs #333)

Status on 2026-12-17. Based on the 15 interviews in [cusdev-log.md](cusdev-log.md) and [cusdev-synthesis.md](cusdev-synthesis.md). The thresholds below are **proposals for the team to approve**, not measured results. The only numbers here that are measured are the interview counts.

## Evidence so far

| Question | Evidence | Source |
|---|---|---|
| Do target users have the problem? | 13 of 15 described a concrete problem; 5 of 15 lost or reconciled each other's changes, 4 of 15 had formatting break | Synthesis, "What hurts" |
| How much does it cost them? | Minutes per incident (5–40+ min), rarely an hour | Synthesis, table |
| Do they pay for a tool now? | **0 of 15** pay themselves; 4 use a plan someone else pays for | Synthesis, "What they pay" |
| Will they try ours? | 15 of 15 agreed to a short test session; none has happened yet | Synthesis, "Next step" |

## Decisions already forced by the evidence

1. **Kill: a paid plan for individual students.** 0 of 15 pay out of pocket and all say the free plans meet their needs. We do not build pricing aimed at students paying themselves.
2. **Keep the problem, change who pays.** The paths the synthesis names: a free tier for students with paid team or institution plans, or a university licence. Both are untested.

## Gates still open

The office-hours memo ([office-hours.md](office-hours.md), KILL/CONTINUE) set a gate for 2026-12-31: fewer than 3 of the 15 describe losing work or overwriting changes **and** agree to use collab-editor on a real document → change the segment or the problem. Its first half is met (5 of 15). Its second half needs the test sessions: agreeing to a session is not yet using the editor on a real document.

| # | Gate (proposal) | Measured by | Continue if | Pivot if |
|---|---|---|---|---|
| G1 | Real use | The 15 agreed test sessions | 3 or more of 15 put a real course document into collab-editor | Fewer than 3: change the segment (for example, teams outside university) or the problem |
| G2 | Switching from Google Docs | Same sessions, asked after the session about the next shared document | 3 or more say what they would move, and then do it | Nobody moves: we are a convenience gain over Google Docs, not a reason to switch (synthesis, point 1) |
| G3 | Someone pays | Pre-sale or payment link to a team, club or university contact (office-hours action C, #332) | 3 priced yeses | 0 yeses after the sessions: no paying customer; keep it as a course project, do not spend on growth |

Dates for G1–G3 are for the team to set when it approves this file. Until then, none of them counts as passed or failed.
