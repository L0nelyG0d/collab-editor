# Proposed updates

Proposals only. **Do not start anything here without the user's approval and its own labeled issue.** Defects belong in `problems.md`. When an item is approved, create the issue, add it to `tasks.md` and remove it from this file.

Checked on 2026-12-10, `main` at `f95e0d8`.

## A. Required by the course, not done yet

Not defects, but `final-project-requirements.md` asks for them by 17 December 2026, 23:59. Each needs an issue and an owner. Already tracked: domain and TLS in #11, separate deploy roles and database users in #44, browser tests in #9.

| Item | State in the repository | Needs a decision |
|---|---|---|
| Observability (§3.5): traces, metrics, JSON logs, dashboards, phone alerts | Structured logs and `sync_stats` (#191); traces still open (#117) | Decided (ADR 0001): Grafana Cloud Free; traces in #117 |
| Load tests from 1K to 100K users (§2.6) | Suite built (#175) | Decided (ADR 0001): free load testing only; RDS stays `db.t4g.micro` and the report names the tier where it breaks (#190 option A) |
| Several replicas, HPA and PDB (§3.4) | The chart has them switched off. Decided (ADR 0001, #176): PostgreSQL `LISTEN/NOTIFY` between pods; cross-pod sync is built behind `SYNC_FANOUT=postgres` (#184), the login and register limits are shared in PostgreSQL (#183); access changes across pods (#185) and the replicas themselves (#189) remain | None left: #185, then #189 |
| Redis or an async queue (`rules.md` §5) | Done (#193): a PostgreSQL job queue (`backend/jobs.go`, `FOR UPDATE SKIP LOCKED`), the hourly purge runs on it | Decided: option A, $0 |
| Three external APIs (§2.5) | None | Which ones |
| Migrations as a pre-deploy job (`rules.md` §5, #11) | `schema.sql` runs at server start under a lock | How to run it before the rollout: a Helm `pre-upgrade` hook with a `migrate` subcommand, or a Kubernetes Job started by `scripts/deploy-eks.sh` |
| Terraform plan previews on pull requests (§3.6, `rules.md` §5) | `ci.yml` has no Terraform job | A read-only AWS role for pull requests, and how to keep secret values out of the output |
| Backup restore drill, runbooks, postmortem, cost report (§3.6) | None; RDS keeps backups for 1 day (Free Plan) | Who runs the drill |
| `docs/product`, `docs/specs`, `docs/agents`, `docs/load-testing`, `docs/infra`, `presentation/` | These folders do not exist; specs are in `_docs/` | Move or link `_docs/` |

## B. Optional improvements

| Proposal | Why | Effort |
|---|---|---|
| Show the commit SHA in `/healthz` | The smoke test cannot prove which version answers | Small |
| Static checks of Terraform and the Helm chart in CI (`terraform validate`, `helm lint`) | `ci.yml` checks neither; errors show only at deploy time | Small |
| Pin the base images in `Dockerfile` by digest | Tags such as `node:22-alpine` change; workflows already pin by SHA | Small |
| Session revocation ("log out everywhere") | A copied JWT stays valid for up to 7 days, and an open socket outlives log out | Medium, adds a column |
| Split large edits into several updates | One change over 1 MiB, such as a big paste or a restored version, stops sync and can only be discarded | Medium |
| Measure memory with large documents | The pod limit is 256 MiB, and each join queues the whole document (up to 8 MiB of snapshot plus the log) in memory | Medium, part of the load tests |

Suggested order: from A, observability first, because load tests and the failure drill depend on it, then the decision on replicas. From B, the four small checks on top.
