# ADR-0011: Outbound Telegram access-request notifications

- Status: accepted
- Date: 2026-12-16
- Issues: #339

## Context
Document owners need timely notifications when another user requests access (`POST /api/documents/{id}/access-requests`). The endpoint must keep its anti-enumeration contract (`202 Accepted` with no body immediately in all cases), never block the HTTP request on an external API, avoid duplicate notifications on repeated requests, and follow ADR-0010's external API resilience rules without adding Go dependencies.

## Decision
We add a plain `net/http` Telegram Bot API (`sendMessage`) client in `backend/telegram.go` configured via `TELEGRAM_BOT_TOKEN` (optional `TELEGRAM_API_BASE_URL` for local `httptest.Server` tests). When `TELEGRAM_BOT_TOKEN` is unset, notifications are a graceful no-op. Each attempt has a 10 s timeout, up to 2 retries on 429/5xx/network/timeout errors with exponential backoff and jitter, a shared circuit breaker (5 consecutive failures -> 30 s cooldown), disabled redirects, bounded response reads, and strict redaction of `TELEGRAM_BOT_TOKEN` from all error strings and logs.

Users link or unlink their `telegram_chat_id` via `PUT /api/me/telegram` (`^-?[0-9]{1,32}$`, empty or `null` unlinks). `requestAccess` uses a single CTE (`INSERT INTO access_requests ... ON CONFLICT (doc_id, user_id) DO NOTHING RETURNING doc_id`) so idempotency is enforced by PostgreSQL (`RowsAffected == 1`), and dispatches the plain-text notification asynchronously using `context.WithoutCancel`, a bounded semaphore, and `Server.Shutdown` drain.

## Consequences
- Access-request latency and availability are isolated from Telegram API slowness or outages.
- Duplicate `POST /api/documents/{id}/access-requests` calls insert 0 rows and never send duplicate messages.
- Plain-text `sendMessage` avoids Markdown/HTML injection from document titles or usernames.
- Breaker state is per pod, matching ADR-0010.

## Alternatives considered
- **Blocking `sendMessage` inside `requestAccess`**: would couple `202` latency to Telegram and leak existence/owner configuration via timing.
- **Persistent `jobs` queue for every notification**: adds DB churn for best-effort notifications; bounded async dispatch with retry + breaker is simpler and can be moved to `jobs` later if guaranteed delivery across pod restarts is needed.
