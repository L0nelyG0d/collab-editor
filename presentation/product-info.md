# Product: summary sheet (Part 1)

This sheet records what the product is, what was validated and what was not, as of 2026-12-17. It uses only what the repository and GitHub show. No interviews were run, so there are no users, revenue or conversion figures here.

## What we built

**collab-editor** is a web editor where several people write the same document at the same time. They see each other's cursors, can keep writing offline, and never lose a change the app has acknowledged ([`docs/specs/PRD.md`](../docs/specs/PRD.md)).

The PRD names the problem as small teams writing course reports, specs and meeting notes. Without a shared editor they send files back and forth, overwrite each other's changes and lose work when the connection drops.

```mermaid
flowchart LR
    P[Problem<br/>files sent back and forth,<br/>overwritten, lost offline] --> S[Solution<br/>live CRDT co-editing,<br/>offline copy, sharing by role]
    S --> F[Built features<br/>accounts · documents · co-editing<br/>sharing · versions · offline · AI actions]
    F --> V{Validation<br/>with real users}
    V -.->|not done yet| N[Next: Mom Test interviews<br/>#331, external users #334]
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

## Requirement checklist (Part 1)

✅ done with evidence · ⚠️ partly done · ❌ not done

| Req. | Item | Status | Evidence / what is missing |
|---|---|:-:|---|
| 1.1 | Problem, users, roles, scope written down | ✅ | `docs/specs/PRD.md`, #268 |
| 1.2 | gstack validation trail (office-hours, CEO, eng, design review) | ❌ | #330 open. The gstack skills are listed in the skills inventory but there is no record of them being run on the product |
| 1.3 | Mom Test interview script | ✅ | `docs/product/cusdev-script.md` (PR #367) |
| 1.3 | 15 interviews: log and synthesis | ❌ | #331 open. `cusdev-log.md` and `cusdev-synthesis.md` are templates; **0 interviews done** |
| 1.4 | 3+ demand and willingness-to-pay proofs | ❌ | #332 open |
| 1.5 | Competitive teardown, kill/pivot criteria, unit economics, growth loop | ❌ | #333 open |
| 1.5 | 20 external users, acquisition funnel | ❌ | #334 open. No external users recorded |
| 1.5 | CHANGELOG with 3 iteration cycles under 24 h | ❌ | #334 open. Merged-PR history exists (141 PRs) but no user-driven iteration cycle |

## What the product side has that is real

- Production at **collabeditor.com** with TLS A+, alerts and rollback (see `infra-info.md`).
- A written PRD, data model and OpenAPI contract (`docs/specs/`).
- An interview script ready to use (`docs/product/cusdev-script.md`).

## Not done: next steps

1. Run 15 Mom Test interviews with the script, then fill the log and synthesis (#331).
2. Run the gstack office-hours and review skills on the product and save their output (#330).
3. Collect demand and willingness-to-pay evidence (#332).
4. Write the competitor teardown and kill/pivot criteria. Write unit economics from real AWS costs, with prices marked as assumptions (#333).
5. Bring in 20 external users and keep a CHANGELOG of iterations driven by their feedback (#334).
