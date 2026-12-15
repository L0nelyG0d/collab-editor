# ADR-0003: One Go binary on one origin, cookie session with an Origin check

- Status: accepted
- Date: 2026-12
- Issues: #1, #3, #8

## Context
The app needs a REST API, a WebSocket and the built frontend. Splitting them across origins brings CORS, cross-site cookies and token storage in JavaScript.

## Decision
One Go process (`net/http`, no framework) serves the REST API, the sync WebSocket and the built React app; one image, one origin. The session is a JWT (HS256, 7 days) in an HttpOnly, SameSite=Lax cookie, Secure in production. Every write rejects a foreign `Origin` (403) and a non-JSON body (415), which with SameSite is the CSRF defence. The WebSocket handshake checks the cookie, the document role and the `Origin`.

## Consequences
- No CORS, no tokens readable by scripts, one artifact to build, scan and deploy.
- Tokens cannot be revoked before expiry; sign-out clears the cookie only.
- Scaling the API and the sync server separately would need a split later.

## Alternatives considered
- **Separate SPA host (Vercel) + API**: cross-origin cookies or bearer tokens in JavaScript.
- **Server-side sessions table**: revocable, but one more read per request; kept as an option if revocation becomes a requirement.
