# Architecture Decision Records

Why the main architectural choices were made. One file per decision, numbered, never rewritten: a changed decision gets a new ADR that supersedes the old one. Use [template.md](template.md).

| ADR | Decision | Status |
|---|---|---|
| [0001](0001-yjs-crdt-with-opaque-server-log.md) | Yjs CRDT in the clients, opaque update log on the server | accepted |
| [0002](0002-update-log-with-client-compaction.md) | Update log with client-made compaction | accepted |
| [0003](0003-single-go-binary-and-cookie-session.md) | One Go binary on one origin, cookie session with an Origin check | accepted |
| [0004](0004-postgresql-as-the-only-stateful-store.md) | PostgreSQL as the only stateful store | accepted |
| [0005](0005-trusted-editors.md) | Editors are trusted with document content | accepted |
| [0006](0006-aws-eks-rds-terraform-helm.md) | AWS EKS + RDS, Terraform and Helm, GitHub OIDC | accepted |
| [0007](0007-versioned-schema-gate.md) | Versioned schema gate instead of a migration tool | accepted |
| [0008](0008-pgbouncer-transaction-mode.md) | Optional in-cluster PgBouncer in transaction mode | accepted, off by default |
| [0009](0009-alerts-to-telegram-with-ai-responder.md) | Alerts to Telegram with a read-only AI responder | accepted |
| [0010](0010-external-api-resilience.md) | Resilience rules for external APIs | accepted, PR #265 in review |
| [0011](0011-telegram-access-notifications.md) | Outbound Telegram access-request notifications | accepted |

Pending: the capacity plan for 100K users and cross-pod collaboration (#176).
