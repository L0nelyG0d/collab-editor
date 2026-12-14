# ADR-0004: PostgreSQL as the only stateful store

- Status: accepted
- Date: 2026-12
- Issues: #3, #183, #92

## Context
The app needs durable documents, but also shared counters (login limits), a once-per-cluster job (the trash purge) and storage counters. A second store such as Redis adds a service to run, secure, monitor and pay for on a Free Plan budget.

## Decision
Everything stateful lives in PostgreSQL (RDS): documents and logs; login and register limits in `rate_limits`, one statement per attempt, shared by all pods (#183); the hourly purge claims its run in `job_runs` with an advisory lock; usage counters kept by triggers (#92). If the database is down, limited endpoints answer 503 instead of skipping the limit.

## Consequences
- One stateful service to back up, monitor and secure; limits hold across pods.
- Every limited request costs a database write; table growth needs bounds (#222) and a purge.
- Pub/sub between pods for sync will use PostgreSQL `LISTEN/NOTIFY` (#184) rather than a broker.

## Alternatives considered
- **Redis for limits and pub/sub**: faster counters, but another service and cost.
- **In-memory limits per pod**: wrong as soon as there are two pods (the reason for #183).
