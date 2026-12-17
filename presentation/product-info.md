# Product: summary sheet (Part 1)

This sheet records what the product is, what was validated and what was not, as of 2026-12-17. It uses only what the repository and GitHub show. Interview numbers come from [`docs/product/cusdev-synthesis.md`](../docs/product/cusdev-synthesis.md) (15 interviews, #331). There are no external users, revenue or conversion figures yet.

## What we built

**collab-editor** is a web editor where several people write the same document at the same time. They see each other's cursors, can keep writing offline, and never lose a change the app has acknowledged ([`docs/specs/PRD.md`](../docs/specs/PRD.md)).

The PRD names the problem as small teams writing course reports, specs and meeting notes. Without a shared editor they send files back and forth, overwrite each other's changes and lose work when the connection drops.

```mermaid
flowchart LR
    P[Problem<br/>files sent back and forth,<br/>overwritten, lost offline] --> S[Solution<br/>live CRDT co-editing,<br/>offline copy, sharing by role]
    S --> F[Built features<br/>accounts · documents · co-editing<br/>sharing · versions · offline · AI actions]
    F --> V[Validation<br/>15 Mom Test interviews #331]
    V -.->|next| N[15 test sessions,<br/>demand proofs #332,<br/>external users #334]
```

## Built features (from the PRD scope table)

| Area | What works | Issues |
|---|---|---|
| Accounts | Register, sign in, sign out, 7-day session, attempt limits | #3, #36, #183 |
| Documents | Create, rename, search, duplicate, trash, restore | #4, #19, #179 |
| Co-editing | Live edits and cursors (Yjs CRDT), toolbar, comments | #6, #7, #15, #17 |
| Sharing | Roles, link access, access requests, ownership transfer | #10, #18 |
| History | Named versions: save, preview, restore, delete | #14, #43 |
| Offline | Local copy, PWA shell, warning before losing unsynced edits | #12, #39, #88–#90 |
| AI actions | Summarize and improve with Gemini | #264 |
| Notifications | Telegram message on an access request | #339 |

## Interview results (#331)

15 Mom Test interviews with university students who recently co-authored a document ([log](../docs/product/cusdev-log.md), [synthesis](../docs/product/cusdev-synthesis.md), [script](../docs/product/cusdev-script.md)).

| Finding | Number |
|---|---|
| Confirmed target users | 15 of 15 |
| Described a concrete problem | 13 of 15 (P03 and P11 had none) |
| Lost, overwritten or conflicting edits; "which copy is the latest?" | 5 of 15, 5 – 40+ min each |
| Layout and formatting break when several people edit or on another device | 4 of 15, 5 – 25 min each |
| Access blocked, unsure work was saved, unnoticed comment, new teammate lost | 1 of 15 each (~15 min, 7 – 10 min, ~1 hour, 5 – 7 min) |
| Pay for a document tool out of their own pocket | 0 of 15 |
| Use a paid plan someone else covers (family, sister, university) | 4 of 15 |
| Agreed to a short test session | 15 of 15 |

What it means: the problem is real and frequent, but small per incident (minutes, rarely an hour). Willingness to pay is **not** shown, so monetisation cannot rely on students paying directly; paths to test are a free student tier with paid team or institution plans, or a university licence. Not validated yet: anyone choosing our editor over Google Docs.

## Requirement checklist (Part 1)

✅ done with evidence · ⚠️ partly done · ❌ not done

| Req. | Item | Status | Evidence / what is missing |
|---|---|:-:|---|
| 1.1 | Problem, users, roles, scope written down | ✅ | `docs/specs/PRD.md`, #268 |
| 1.2 | gstack validation trail (office-hours, CEO, eng, design review) | ⚠️ | #330 open. `docs/product/office-hours.md`: run without founders, memo is a draft. CEO, eng and design reviews not run (PR #386) |
| 1.3 | Mom Test interview script | ✅ | `docs/product/cusdev-script.md` (PR #367) |
| 1.3 | 15 interviews: log and synthesis | ✅ | `docs/product/cusdev-log.md`, `cusdev-synthesis.md`: 15 interviews (PR #387, #331) |
| 1.4 | 3+ demand and willingness-to-pay proofs | ❌ | #332 open |
| 1.5 | Competitive teardown, kill/pivot criteria, unit economics, growth loop | ❌ | #333 open. `docs/product/unit-economics.md` is a draft: costs from the repo, prices as assumptions |
| 1.5 | 20 external users, acquisition funnel | ❌ | #334 open. No external users recorded |
| 1.5 | CHANGELOG with 3 iteration cycles under 24 h | ❌ | #334 open. Merged-PR history exists (141 PRs) but no user-driven iteration cycle |

## What the product side has that is real

- Production at **collabeditor.com** with TLS A+, alerts and rollback (see `infra-info.md`).
- A written PRD, data model and OpenAPI contract (`docs/specs/`).
- A Mom Test script, a log of 15 interviews and their synthesis (`docs/product/`).

## Not done: next steps

1. Run the 15 test sessions the interviewees agreed to and measure whether they come back (next step in `docs/product/cusdev-synthesis.md`).
2. Finish the gstack trail with the founders: answer office-hours Q2 and Q3, then run the CEO, eng and design reviews (#330).
3. Collect demand and willingness-to-pay evidence (#332).
4. Write the competitor teardown and kill/pivot criteria. Replace the unit-economics estimates with the real AWS bill and tested prices (#333).
5. Bring in 20 external users and keep a CHANGELOG of iterations driven by their feedback (#334).
