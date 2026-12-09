# Backlog

Issue numbers match task numbers. Worked in order, no dates.

| # | task | depends on | label |
|---|---|---|---|
| 1 | Project skeleton: Go server with /healthz, React app, Makefile, test database script | - | mvp |
| 2 | CI workflow: format, vet, tests, build, OpenAPI lint, secret scan | 1 | devops |
| 3 | Database schema and authentication API | 1 | mvp |
| 4 | Documents API with permission checks | 3 | mvp |
| 5 | Frontend: register, log in, document dashboard | 4 | mvp, ui |
| 6 | WebSocket sync server with persistence | 4 | mvp |
| 7 | Editor page: TipTap, Yjs provider, live cursors | 5, 6 | mvp, ui |
| 8 | Dockerfile and docker-compose; server serves the built frontend | 7 | devops |
| 9 | Playwright end-to-end tests and E2E workflow | 8 | devops |
| 10 | Sharing and roles (API and UI) | 7 | mvp, ui |
| 11 | AWS deployment: Terraform, ECR/EKS, managed PostgreSQL, CI/CD and live verification | 2, 8, 9, 23 | devops |
| 12 | Offline editing and PWA app shell | 7 | ui |
| 13 | Update log compaction | 7 | |
| 14 | Version history | 10 | ui |
| 15 | Comments | 10 | ui |
| 16 | README, polish, accessibility pass, redeploy | all | ui |
| 23 | Agent rules for AWS deployment work (`_docs/rules.md`, root `AGENTS.md`) | - | devops |
