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
| 17 | Formatting toolbar: fonts, sizes, colours, alignment, lists | - | mvp, ui |
| 18 | Access control: link sharing, request access, transfer ownership | - | mvp |
| 19 | Document features: duplicate, trash and restore, download, search, print | - | mvp, ui |
| 20 | Full code review and fixes | 1-19 | mvp |
| 21 | Review round 2 fixes | - | mvp |
| 23 | Agent rules for AWS deployment work (`_docs/rules.md`, root `AGENTS.md`) | - | devops |
| 27 | Architecture map and end-to-end logic docs | - | documentation |
| 28 | Problem register and team handoff process | - | documentation |
| 29 | Improvement proposals, separate from real problems | - | documentation |
| 30 | Login and register limits are shared by all users behind the proxy | 11 (live check) | bug, devops |
| 31 | Compaction can delete updates while two pods overlap during a deploy | - | bug |
| 32 | Logging out deletes unsynced offline edits of closed documents | - | bug, ui |
| 33 | No storage limits per user: one account can fill the database | - | bug |
| 43 | Delete saved versions (postponed) | 33 | enhancement, ui |
| 44 | Separate dev and prod deploy access and database users | 11 (PR #42) | devops |
| 46 | Members can forge cursor and comment names, or store broken Yjs data (needs a decision) | - | bug, question |
| 47 | Add course labels and tag all issues and pull requests | - | documentation, ci-cd |
| 49 | Plan section 2.7: advanced AI-native challenges | - | spec, ai-agent, ci-cd |
| 50 | Anti-slop quality gates in CI | - | feature, ci-cd, security |
| 51 | Zero-drift contract gates | - | feature, ci-cd, spec, frontend, backend |
| 52 | TDD bug-to-regression loop | - | feature, ai-agent, unit-test, ci-cd |
| 53 | Red-team QA subagent and skill | 52 (merged and closed) | feature, ai-agent, skills, security |
| 54 | AI agent FinOps dashboard | Orchestrator with persisted run logs and read-only access | feature, finops, ai-agent, observability, blocked |
| 55 | Deterministic evals for AI features | Implemented AI feature and approved eval criteria | feature, ai-agent, needs-decision, blocked, ci-cd |
| 70 | Production outage and SLO alerts to Telegram | 11 | feature, infra, observability |
| 71 | AI On-Call Responder: read-only diagnosis attached to each alert | 70 | feature, observability, ai-agent, infra |
| 191 | Sync and pool stats in logs for load-test evidence | - | feature, backend, observability |
| 262 | Skills inventory: 10+ GitHub skills and 3 custom skills (course §2.2) | - | documentation, feature, ci-cd, ai-agent, skills |
| 264 | External API 1/3: Gemini AI actions with timeout, retries and circuit breaker (course §2.5) | - | feature, backend |
| 268 | Specs and ADRs: docs/specs and docs/adr | - | documentation, spec |
| 289 | Subdomains api., dev. and obs.collabeditor.com on HTTPS, explicit prod Ingress hosts (also the route side of #250) | 11 | feature, infra, security |
| 295 | Run schema migrations as a forward-only pre-deploy Job (#11 criterion 8) | 11, 178 | feature, infra, ci-cd, devops |
| 296 | Production environment: restrict to main and prevent self-review (prod OIDC role reachable from any branch) | 11 | bug, devops, ci-cd, security |
| 297 | Prod Terraform drift: #141 RDS log export and on-call Lambda/IAM changes merged but not applied | 11, 141, 118 | bug, infra, observability |
| 315 | deploy-eks.sh: a failed apply of the runtime Secret prints its values into the public Actions log | 299 | bug, infra, ci-cd, security |
| 317 | metrics-server add-on installs 2 replicas; the #188 node sizing assumes 1 | 188 | bug, infra, finops |
| 319 | App containers have no CPU limit (#11 criterion 7) | 11 | bug, infra, devops |
| 321 | Cluster Autoscaler never starts: ClusterRole lacks resource.k8s.io read access | 188 | bug, infra, devops |
| 344 | Chaos Game Day: 2 failure drills, postmortem-01 and RUNBOOKS for the top 5 failures (course §3.6) | 70, 71 | feature, infra, observability |
| 347 | Reconcile the problem register, README and course progress with main | — | documentation, infra |
| 391 | README: system-context diagram from ARCHITECTURE.md | - | documentation, infra |
| 393 | gitleaks: allowlist of the fake secret32 in server_test.go | - | bug, security, chore |
