# ADR-0008: Optional in-cluster PgBouncer in transaction mode

- Status: accepted (off by default)
- Date: 2026-12
- Issues: #177, #186, #230, #231, #232, #234

## Context
Each app pod holds its own pool. With several replicas the connections to a `db.t4g.micro` RDS instance (about 80–110 `max_connections`) run out before CPU does.

## Decision
An in-cluster PgBouncer (`deploy/helm/pgbouncer`) in transaction mode can sit between the app pool and RDS, so RDS sees a fixed number of connections however many pods run. It is off by default and switched on per namespace. Connections that need a session (`LISTEN`, session advisory locks, `SET` without `LOCAL`) use the direct `DATABASE_LISTEN_URL`. pgx runs in `cache_describe` mode because PgBouncer closes clients that re-send a failed named statement.

## Consequences
- Connection count is bounded for scale-out.
- Every session-level feature must use the direct URL; open residuals are tracked in #231 and #234.
- One more component to roll out and monitor.

## Alternatives considered
- **RDS Proxy**: managed, but a paid service outside the Free Plan.
- **Smaller pools per pod**: does not scale with replicas.
