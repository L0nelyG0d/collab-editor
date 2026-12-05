# Questions for the user

| # | Question | Default used | Status |
|---|---|---|---|
| Q1 | Hosting for the live URL | Render free web service (Docker) + Neon Postgres, single instance | open, needed before task 11 applies anything |
| Q2 | Visual style | `DESIGN.md`, from the frontend design skill (user decision 2026-12-05) | answered |

## Implementation choices made by the team (no answer needed)
- A write with a body that is not JSON gets 415.
- Usernames are not lowercased.
- The session cookie drops `Secure` only when `APP_ENV=development`.
- Rate limits per 15 minutes: login 5 per IP and username, 30 per IP; register 10 per IP. Revisit for E2E (#9) and behind a proxy (#11).
