# ADR-0010: Resilience rules for external APIs

- Status: accepted (implemented in PR #265, in review)
- Date: 2026-12-14
- Issues: #264

## Context
The course asks for external API integrations with timeouts, retries, circuit breakers and mocks in CI. A slow or failing provider must not hold request goroutines or make every user wait.

## Decision
Every external client follows the Gemini client in `backend/ai.go`:
- a timeout per try (10 s);
- retries only for errors that may pass (429, 5xx, network errors, timeouts), at most 2, with exponential backoff and jitter;
- a circuit breaker per client: open after 5 failures in a row, one trial call after 30 s; refused input and callers who left do not count. A request admitted before the circuit opened cannot resolve its trial;
- the feature is off when its key is not set (503), and keys come only from the environment;
- logs name the error only, never the key, the prompt or the answer;
- tests use a local fake server (`httptest`), never the real API.

## Consequences
- Failure of a provider degrades one feature, not the app.
- Breaker state is per pod; with several pods each learns on its own (acceptable at this scale).

## Alternatives considered
- **A resilience library** (for example `sony/gobreaker`): needs approval as a dependency; the logic is about 60 lines.
- **No breaker, only timeouts**: every request would still wait the full timeout during an outage.
