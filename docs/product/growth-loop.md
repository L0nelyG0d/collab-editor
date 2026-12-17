# Growth loop: share link → access request → new author (Refs #333)

Status on 2026-12-17. The loop is built into the product; **it has not been measured**. There are no external users yet (#334), so there are no conversion or loop numbers here.

## The loop

```mermaid
flowchart LR
    A[Author writes a document] --> B[Shares it: invites a member<br/>or turns on link access]
    B --> C[Teammate opens /d/id]
    C --> D{Signed in?}
    D -- no --> E[Login / register,<br/>then back to the document]
    D -- yes --> F{Has access?}
    E --> F
    F -- no --> G[Request access]
    G --> H[Owner notified on Telegram<br/>and in the share dialog]
    H --> I[Owner approves with a role]
    F -- yes --> J[Co-edits live]
    I --> J
    J --> K[New user creates<br/>their own document]
    K --> A
```

Why this loop: every interviewee works on a shared document with at least one other person ([cusdev-log.md](cusdev-log.md)). Each shared document brings in the co-authors who do not have an account yet. The access-request step matches a pain we heard: a teammate who could only view waited about 15 minutes for the creator on WhatsApp (P05).

## Traced to code

| Step | Code |
|---|---|
| Invite a member with a role | `PUT /api/documents/{id}/members/{username}` (`backend/server.go`, `backend/members.go`); `InviteForm` in `frontend/src/editor/ShareDialog.tsx` |
| Turn on link access | `PUT /api/documents/{id}/link-access` → `setLinkAccess` (`backend/access.go`) |
| Open the link signed out, sign in, come back | `RequireAuth` and `SignedOutOnly` in `frontend/src/App.tsx` keep the document path in `from` and return to it after sign-in |
| Request access | "Request access" button in `frontend/src/pages/EditorPage.tsx` → `POST /api/documents/{id}/access-requests` → `requestAccess` (`backend/access.go`) |
| Owner is notified | `dispatchAccessNotification` (`backend/access.go`) → Telegram Bot API in `backend/telegram.go` (#339) |
| Owner approves or denies | Share dialog (`ShareDialog.tsx`, `approve`) → `POST …/access-requests/{username}/approve` or `DELETE …/access-requests/{username}` (`approveAccessRequest`, `denyAccessRequest`) |
| Co-editing | WebSocket `GET /api/documents/{id}/ws` (`backend/sync.go`) |

## Unverified assumption (#399)

> **Not verified.** The loop assumes that a shared document turns invited co-authors into **new authors** who start documents of their own (step K above). Nothing in the repository measures this, and there are no external users yet (#334). Source: CEO review finding C2 ([ceo-review.md](ceo-review.md), "Findings and decisions").

**Against the 15 interviews** ([cusdev-synthesis.md](cusdev-synthesis.md), [cusdev-log.md](cusdev-log.md)): the interviews **neither confirm nor contradict** step K. No question asked whether an invited co-author later started a document of their own.

- They do support the first steps. Every interviewee co-writes with others, and documents spread by a shared link: in P10, the class representative created the Google Doc and shared the link. The access-request step matches P05, a view-only teammate who waited about 15 minutes for the creator.
- One signal to watch: in P10, one person (the class representative) created the document for everyone. If that pattern is common, invited co-authors may never become authors themselves.
- The synthesis itself lists "anyone choosing our editor over Google Docs" as **not validated** ([cusdev-synthesis.md](cusdev-synthesis.md), "What this means for the product", point 4).

## Loop metrics: definitions (#399)

No conversion may be claimed until these are counted. Each metric below has a fixed definition, so a number can be compared between weeks.

| # | Metric | Definition (per calendar week, UTC) | Countable from today's tables? |
|---|---|---|---|
| M1 | Shares | Members added by someone other than themselves: rows of `doc_members` with `added_at` in the week and `added_by` ≠ `user_id` | **Yes** (`backend/db/schema.sql`: `doc_members.added_by`, `added_at`). It also counts approved access requests, which cannot be told apart from invites (M5). `added_by ≠ user_id` leaves out the former owner's row after a transfer (`backend/access.go`) |
| M2 | Link-access turned on | Documents whose `link_role` changed from NULL to a role in the week | **No.** `documents.link_role` has no timestamp or history |
| M3 | Share → open | Invited members or link visitors who open the document (WebSocket join) within 7 days of being added | **No.** Joins are not stored, and link visitors who are not members leave no row |
| M4 | Access requests | Requests created in the week | **No, not reliably.** `access_requests` keeps only *pending* rows: approve and deny both delete the row (`takeRequest` in `backend/access.go`, the approve path in `backend/access.go` and `backend/members.go`) |
| M5 | Request → approve | Approved requests ÷ all requests, and the median time to approval | **No.** After approval, the member row cannot be told apart from a direct invite |
| M6 | New author | Users first added to someone else's document (first `doc_members` row) who own a document with `documents.created_at` later than that | **Yes** (`users`, `doc_members`, `documents.owner_id`, `created_at`) |

**Loop success test (proposal, to be approved by the team):** M6 > 0 among users who arrived through M1 or a link, measured over the 15 test sessions.

### What has to be added before M2–M5 can be counted

This list is not implemented here: it is a code change and needs its own issue.

1. Keep access requests after they are decided: a decision column and a timestamp, instead of deleting the row.
2. Record when link access changes, and to which role.
3. Record a member's first join of a document, or a structured log line on join with `doc_id` and `user_id` (JSON logs already carry `user_id`, #114).
