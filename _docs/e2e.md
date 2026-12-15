# End-to-end logic

How the parts work together. Contracts are in `plan.md` and `openapi.yaml`, files in `architecture-map.md`. This describes the application flow, not the Playwright suite (that is #9).

```
Browser                          AWS                                 Data
React + TipTap  -- REST ------>  ALB -> Traefik -> Go server ------> PostgreSQL (RDS)
Y.Doc + provider == WebSocket =>                   hub / room ----->  documents, doc_updates
IndexedDB (offline copy)                           static files
```

Locally Vite (:5173) proxies `/api` to Go (:8080). In the image Go serves the frontend itself, so everything is one origin.

## User scenarios

| Scenario | Frontend | API | Backend and tables |
|---|---|---|---|
| Register, log in | `AuthPage` -> `AuthContext` | `POST /api/register`, `/login` | `auth.go`: limit, bcrypt, JWT cookie; `users` |
| Open the app | `AuthProvider` | `GET /api/me` | `requireAuth`; offline, the cached profile is used |
| List, search, create | `DashboardPage` | `GET`, `POST /api/documents` | `documents.go`; `documents`, `doc_members` |
| Write together | `EditorPage` -> `useCollab` -> `provider` | `GET /api/documents/{id}`, then `/ws` | `sync.go`; `doc_updates`, `documents.snapshot` |
| Share | `ShareDialog` | `/members`, `/link-access`, `/transfer` | `members.go`, `access.go`; the hub closes changed sockets |
| Ask for access | `NeedAccess` in `EditorPage` | `/access-requests` (always 202) | `access.go`; `access_requests` |
| Comment | `CommentsPanel` -> `comments.ts` | none, travels as a Yjs update | stored as part of the document |
| Version, restore | `VersionsPanel`, `VersionPreview` | `/versions` | `versions.go`; a restore is a normal edit, after saving the current text |
| Trash, restore | `DashboardPage`, `TrashPage` | `DELETE`, `/restore` | `trashed_at`; purged after 30 days |
| Export, print | `FileMenu` -> `exportDoc.ts` | none | in the browser only |

## Authorization

1. `guardWrites` (`server.go`) rejects writes from a foreign `Origin` (403) or with a body whose `Content-Type` is not `application/json` (415). Handlers decode the body themselves and answer malformed JSON with 400. With the SameSite=Lax cookie this is the CSRF defence.
2. `requireAuth` (`auth.go`) checks the JWT in the session cookie (HS256, 7 days) and that the user exists. With `COOKIE_SECURE` (every HTTPS release, dev included) the cookie is `__Host-session` (Secure, Path=/, no Domain) and a plain `session` cookie is ignored; only plain-HTTP localhost uses `session` (#294). Tokens cannot be revoked: log out only clears the cookie.
3. `loadDocument` derives the role on each request: owner, else the higher of the member role and the link role. No role gives 404; too low a role gives 403.
4. Some writes check the right again in the database, so a change after step 3 cannot slip through: `renameDocument`, `saveVersion`, trash, restore and link access in the SQL condition, transfer and approving an access request under a row lock. `setMember` and `removeMember` do not: they rely on the check in the handler.
5. The WebSocket handshake checks the session, the document access and the `Origin`. `room.join` reads the role again and refuses the connection if it changed. After that each `UPDATE` is checked against the connection's own write permission (`canWrite`), not the database; when a role changes, the hub closes the affected sockets.

## Live editing

1. `EditorPage` loads the document over REST. `useCollabSession` then creates a `Y.Doc` and starts the IndexedDB copy and the `CollabProvider` together; Yjs merges whichever comes second.
2. `syncSocket` joins the document's `room`, one goroutine that handles joins and updates in a single order.
3. The server sends `STATE` (snapshot, then log rows) and `SYNC_DONE`. The client compares and sends what the server lacks as one `UPDATE`: this is how offline edits arrive.
4. For each `UPDATE`, one transaction increments `documents.last_seq` and inserts into `doc_updates`. Only then come the `ACK` to the author and the broadcast to the others. "Saved" means every local change was acknowledged.
5. Cursors (`AWARENESS`) are relayed and never stored.
6. After more than 200 log rows the server asks the client that wrote the latest update for the full state (`COMPACT_REQUEST`, `COMPACT`), stores it as the snapshot and deletes the rows it covers.

When something goes wrong:

| Event | Result |
|---|---|
| Connection lost | Editing goes on locally; reconnect with backoff (0.5 to 30 s), then step 3 |
| Role changed or removed | Close 4403; the client reads the document again, then reconnects or leaves |
| Document deleted | Close 4404; the local copy is cleared and the user returns to the dashboard |
| Change over 1 MiB | The client stops syncing and offers to discard the unsaved changes |
| Session expired with unsaved edits | The page stays open and asks for the password in place |
| Content from a newer app | The client stops syncing and asks for a reload |
| Server stops | Close 1001; clients reconnect. An update without `ACK` is sent again |

## Delivery

1. **Pull request:** `ci.yml` runs gofmt, vet, Go tests with PostgreSQL, frontend tests and build, OpenAPI lint, actionlint, gitleaks and an image build. There is no browser test on `main` yet (#9).
2. **Merge to `main`:** the same CI, then `deploy.yml` starts if it is green.
3. **Build:** one image tagged with the commit SHA; Trivy blocks fixable HIGH and CRITICAL findings; push to ECR (tags are immutable). AWS access is GitHub OIDC only.
4. **Dev:** `scripts/deploy-eks.sh` writes the runtime Secret from Secrets Manager and runs Helm in `collab-dev` (database `collab_dev`, no public address), then a smoke test; before the Deployment changes, the chart's hook Job `server migrate` applies the schema on direct RDS and a failure stops the deploy with the old pods serving (#295). Dev is separated from prod by namespace and database name only: its database URL keeps the shared RDS credentials, and both deploy jobs assume the same AWS role. Separate roles and database users are pending in #44.
5. **Prod:** a person approves the `production` environment, then the same image goes to `collab-prod`. Helm rolls back if the pod does not become ready.
6. **Start:** the server checks `schema.sql` (version and hash; normally already applied by the migrate Job, so it skips), then `/healthz` (database ping) opens it for traffic.

State on 2026-12-10: prod runs `f95e0d8` on a plain HTTP ALB address with `APP_ENV=development`, because there is no domain and no TLS yet (#11). The ALB ends client connections, and Traefik adds the edge rate limit.
