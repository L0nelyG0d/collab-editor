Commands

- `make setup` - install dependencies
- `make test` - backend (`go test -race ./...`) and frontend tests; `make testdb` starts the throwaway Postgres first
- `cd backend && go test -run TestName ./...`
- `make dev` - backend on :8080 and Vite on :5173; `make e2e` - Playwright

Rules

- Dependencies are tracked in `backend/go.mod`, `frontend/package.json`, `e2e/package.json`
- Pre-approved packages: Go `github.com/jackc/pgx/v5`, `golang.org/x/crypto`, `github.com/golang-jwt/jwt/v5`, `github.com/coder/websocket`; npm `react`, `react-dom`, `react-router-dom`, `@tiptap/*` (free packages only), `yjs`, `y-protocols`, `y-indexeddb`, `lib0`, `vite`, `@vitejs/plugin-react`, `typescript`, `vite-plugin-pwa`, `vitest`, `jsdom`, `@testing-library/*`, `@playwright/test`, and their type packages. Everything else needs the user's approval
- Never commit tokens, passwords, or connection strings, and never paste a secret into a doc, an issue, or a commit message. Keep secrets in environment variables or a git-ignored `.env`
- For design questions, consult the user before changing anything: give several options and show how they would look

Git

- One branch per issue: `issue-<N>-<short-slug>`, created from an up-to-date `main`. The engineer commits only on that branch; QA checks that same branch; the code reviewer reviews it after QA PASS and is the only role that merges it into `main` (see `_docs/process.md`). Nobody commits to `main` directly except the code reviewer's merges and doc-only housekeeping
- Small, regular commits that each leave the tests passing
- Short imperative messages that reference the issue (`Refs #4`); `Closes #4` on the last commit of the issue
- Push your issue branch regularly, and always before a limit or the end of a session (`_docs/process.md`, Handoff Protocol, mandatory). Only the code reviewer pushes `main`, right after merging an approved issue (delete this delegation if you want to approve every push). Never force-push

Documents - look these up when relevant, don't load them all up front

- `_docs/process.md` - how work is organized: roles and the task lifecycle. Read before starting or closing any task
- `_docs/problems.md` - real problems: priority, status, who holds them, what is left. Read the newest copy before starting, update it when something changes
- `_docs/plan.md` - what the app does: features, endpoints, tables, rules
- `_docs/architecture-map.md` - which file does what and where a change goes. Read it instead of scanning the repository
- `_docs/e2e.md` - how a request, an edit and a deploy pass through all layers
- `_docs/tasks.md` - the backlog, one task per GitHub issue
- `_docs/updates.md` - proposals: course requirements not met yet and optional improvements. Nothing in it starts without approval
- `_docs/testing-guidelines.md` - read before writing tests
- `_docs/DESIGN.md` - read before anything touching the UI
- `_docs/rules.md` - deploy, infra and cloud rules (AWS). Read before any deploy, infra or ops task
- `_docs/deploy.md` - how to deploy, roll back and troubleshoot

Test database: throwaway local Postgres 16 on port 54330, `TEST_DATABASE_URL=postgres://test@localhost:54330/collab?sslmode=disable` (`make testdb`; pg_ctl at `/opt/homebrew/opt/postgresql@16/bin`, data in the git-ignored `.pgtest/`).
