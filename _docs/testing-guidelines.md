# Testing guidelines

## Layout
- Tests live next to the code they test
- Test through the public API; test internals only for unexported helpers

## Style
- Table-driven (parameterised) tests for anything with 2+ cases
- Clean up through the test framework's hooks
- Run tests in parallel unless they touch shared state
- Do not add a new assertion library without approval

## What to test
- Behavior through the public API, not implementation details
- Every bug fix gets a regression test that fails without the fix
- Error paths, not just the happy path
- Every endpoint behind auth: a request without a token, and a request for another user's data, must both be rejected

## What not to do
- No mocking of things we own; use a real implementation or a small fake
- No sleeping in tests; use events or an injected clock
- No network calls to external services; use a local test server

## Database tests
- Run against a throwaway database, never the main one. The connection string comes from an environment variable (`TEST_DATABASE_URL`)
- If it is not set, a database-only test skips with a clear message, and the skip is listed in a known-skips file. An unlisted skip fails the run
- Each test creates its own data and removes it afterwards
- Tests that share database rows do not run in parallel

## Frontend tests
- Test what the user sees (text, roles, labels), not component internals

## Running
- The whole suite must pass before committing
- Run race or concurrency checks before closing a task, where the language has them
