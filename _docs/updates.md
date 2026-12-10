# Proposed updates

Proposals only. **Do not start anything here without the user's approval and its own labeled issue.** Defects belong in `problems.md`. When an item is approved, create the issue, add it to `tasks.md` and remove it from this file.

Checked on 2026-12-10, `main` at `f95e0d8`.

## A. Required by the course, not done yet

Not defects, but `final-project-requirements.md` asks for them by 17 December 2026, 23:59. Each needs an issue and an owner. Already tracked: domain and TLS in #11, separate deploy roles and database users in #44, browser tests in #9.

| Item | State in the repository | Needs a decision |
|---|---|---|
| Observability (§3.5): traces, metrics, JSON logs, dashboards, phone alerts | The server writes plain `log.Printf` lines; no metrics or traces | Backend and cost; OpenTelemetry packages are not pre-approved |
| Load tests from 1K to 100K users (§2.6) | Nothing yet | Tool, budget, where to run |
| Several replicas, HPA and PDB (§3.4) | The chart has them switched off; rooms and limits are in process memory | Architecture: Redis or PostgreSQL `LISTEN/NOTIFY` between pods |
| Redis or an async queue (`rules.md` §5) | None | Architecture and cost; can share the choice above |
| Three external APIs (§2.5) | None | Which ones |
| Migrations as a pre-deploy job (`rules.md` §5, #11) | `schema.sql` runs at server start under a lock | How to run it before the rollout: a Helm `pre-upgrade` hook with a `migrate` subcommand, or a Kubernetes Job started by `scripts/deploy-eks.sh` |
| Terraform plan previews on pull requests (§3.6, `rules.md` §5) | `ci.yml` has no Terraform job | A read-only AWS role for pull requests, and how to keep secret values out of the output |
| Backup restore drill, runbooks, postmortem, cost report (§3.6) | None; RDS keeps backups for 1 day (Free Plan) | Who runs the drill |
| `docs/product`, `docs/specs`, `docs/agents`, `docs/load-testing`, `docs/infra`, `presentation/` | These folders do not exist; specs are in `_docs/` | Move or link `_docs/` |

## B. Optional improvements

| Proposal | Why | Effort |
|---|---|---|
| Test the Go routes against `openapi.yaml` | `openapi_test.go` compares the spec with `plan.md` only, so a route can differ from both unnoticed | Small |
| Show the commit SHA in `/healthz` | The smoke test cannot prove which version answers | Small |
| Static checks of Terraform and the Helm chart in CI (`terraform validate`, `helm lint`) | `ci.yml` checks neither; errors show only at deploy time | Small |
| Pin the base images in `Dockerfile` by digest | Tags such as `node:22-alpine` change; workflows already pin by SHA | Small |
| Session revocation ("log out everywhere") | A copied JWT stays valid for up to 7 days, and an open socket outlives log out | Medium, adds a column |
| Split large edits into several updates | One change over 1 MiB, such as a big paste or a restored version, stops sync and can only be discarded | Medium |
| Measure memory with large documents | The pod limit is 256 MiB, and each join queues the whole document (up to 8 MiB of snapshot plus the log) in memory | Medium, part of the load tests |
| Page the document list | `GET /api/documents` returns everything | Small, changes the API |

Suggested order: from A, observability first, because load tests and the failure drill depend on it, then the decision on replicas. From B, the four small checks on top.
