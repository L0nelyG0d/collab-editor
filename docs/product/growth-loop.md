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

## What to measure (not instrumented yet)

None of these is counted today. Each could come from the tables the steps already write (members, access requests, documents), without new tracking:

1. Shares per active author: invites and link-access changes per week.
2. Share → open: invited users or link visitors who open the document.
3. Request → approve: approved access requests out of all requests, and the time to approval.
4. New author: invited users who create a document of their own.

The loop works if step 4 is above zero for users who came through a share. Until the test sessions and external users (#334) exist, it is a design, not a result.
