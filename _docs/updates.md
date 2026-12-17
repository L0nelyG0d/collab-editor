# Proposed updates

Proposals only. **Do not start anything here without the user's approval and its own labeled issue.** Defects belong in `problems.md`. When an item is approved, create the issue, add it to `tasks.md` and remove it from this file.

Section A checked against `625f873` on 2026-12-16. Section B contains earlier proposals.

## A. Course requirements and remaining work

| Area | Evidence on main | Remaining work |
|---|---|---|
| Observability §3.5 | [Metrics, logs, alarms and tracing](alerts.md). #348 added opt-in Go tracing. | Keep proxy tracing off pending #358. Production tracing is on and was checked in Tempo (#381). |
| Load tests §2.6 | [Suite and local results](../docs/load-testing/REPORT.md) distinguish measured and extrapolated tiers. | #346 needs seven real AWS tiers. ADR 0001 limits testing to free runs. Record the RDS limit (#190). |
| Replicas §3.4 | #335 added optional PostgreSQL fan-out for updates and cursors. [ADR 0001](decisions/0001-capacity-100k.md) records alternatives. | Access revocation crosses pods (#185); keep one replica until the rollout checks (#189) are complete. |
| Background jobs | #329 added a [PostgreSQL queue](../backend/jobs.go) and periodic purge. | RDS parameter rollout and verification are separate (#190). |
| Integrations §2.5 | Gemini powers editor AI actions (#264). | Choose and test two additional providers (#339, #340). |
| Migrations | [Helm migration Job](../deploy/helm/collab-editor/templates/migrate-job.yaml) enabled by default (#295). It connects directly to RDS. | Check the Job before each rollout. |
| Infrastructure §3.6 | Offline Terraform checks in [Oncall](../.github/workflows/oncall.yml), [TLS evidence](../docs/infra/), and live AWS WAF with cost report (#345) in [finops.md](../docs/infra/finops.md); [restore drill](../docs/infra/backup-restore-drill.md) (#343). | Read-only plan previews #342. Review the WAF common-rule count metrics before changing them to block. |
| Delivery and agents | [Skills inventory](../docs/agents/SKILLS_INVENTORY.md) and [deployment workflow](../.github/workflows/deploy.yml). | Orchestrator #337 and phone-to-dev #338. |
| Product and submission | [Specifications](../docs/specs/) and [load suite](../docs/load-testing/) exist. | Validation, interviews, demand evidence, economics and usage #330–#334. Presentation and information sheets #336. |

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
