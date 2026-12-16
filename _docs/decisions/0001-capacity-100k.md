# ADR 0001: Capacity plan for 100K users and cross-pod collaboration

- Status: accepted (owner decisions relayed on 2026-12-16; the full proposal, numbers and findings are in #176)
- Issue: #176 (parent); recorded by the first implementing PR, #184
- Scope: the course load tiers 1K to 100K users (`final-project-requirements.md` §2.6, §3.4, §3.6)

## Context

Production was built for one pod: sync rooms (`backend/sync.go`) and, until #183, the login limits lived in process memory, so `replicaCount: 1` and the HPA off; one `t3.small` node; one `db.t4g.micro` RDS instance shared by prod and dev; an unpaged document list; a live write of seven round trips. #176's capacity model (10% of 100,000 users concurrent = 10,000 sockets, about 1,500 sync write transactions per second with client coalescing, about 750 REST requests per second) puts the first limits in the write path and the database, then in rooms that only see their own pod's writes.

## Decisions

| # | Question | Decision | Alternatives dropped |
|---|---|---|---|
| 1 | Cross-pod collaboration transport | **PostgreSQL LISTEN/NOTIFY** (#184). Rooms stay per pod, no sticky routing. A pod publisher batches `pg_notify('collab_sync', ...)` every 10-20 ms (15 ms default) in its own transaction with `synchronous_commit = off`, never inside a write transaction; payloads under 8,000 bytes, updates over about 2 KB as a reference `{doc, seq}`. One dedicated `LISTEN` session per pod, **direct to RDS through `DATABASE_LISTEN_URL`, never PgBouncer in transaction mode**. Notifications are hints: rooms heal gaps from `doc_updates` by `seq`, and catch up after a listener reconnect or overflow, so correctness never depends on delivery. Awareness goes the same way. Access changes and deletions become control messages on the same channel (#185). | Redis pub/sub first (a new moving part; the managed one costs money). Routing each document to one pod (custom hashing proxy, hot documents pin a pod, every scale event moves sockets). Redis stays the **fallback behind the same `fanout` interface** if `pg_stat_activity` shows waits on the notify lock, publish latency p95 exceeds 50 ms, or `pg_notification_queue_usage()` keeps growing. |
| 2 | Connection pooling | In-cluster **PgBouncer** in transaction mode (#186); app pool `DB_MAX_CONNS` (#177). Session state (LISTEN, session locks, plain `SET`) only on `DATABASE_LISTEN_URL` (#231 Semgrep rule). | RDS Proxy (about $22+/month even idle, pins LISTEN sessions). |
| 3 | Rate limits and periodic jobs across pods | PostgreSQL tables (#183): `rate_limits`, one trash purge per cluster under `pg_try_advisory_xact_lock`. | Traefik's Redis-backed limiter (needs Redis). |
| 4 | Replicas | App 2-10 replicas, HPA on CPU 70%, PDB `maxUnavailable: 1`, spread, `preStop` drain (#189), only after #184 and #185 are merged; dev stays at 1. | Fixed replica count without HPA. |
| 5 | Data layer | One-statement live write with O(1) storage check (#180), client coalescing (#181), keyset-paged list (#179), schema DDL skipped when current (#178), bounded sync memory (#182). | An index on `updated_at` / `last_seq` (would turn every keystroke into a non-HOT update). |
| 6 | Nodes | Node group bounds as variables, Cluster Autoscaler, prefix delegation, metrics-server (#188; cap as implemented there, default 4). | Karpenter (more components for no gain at this size). |
| 7 | RDS class for the 25K-100K tiers | **Stay on `db.t4g.micro`** (#190 option A): no resize; the load-test report names the tier where it breaks and why. | B: `db.t4g.medium` for test windows (restart each way); C: `db.t4g.small` permanently (about $18/month). |
| 8 | Async queue (course §3.6) | **PostgreSQL job table**, workers take jobs with `SELECT ... FOR UPDATE SKIP LOCKED` (#193 option A), $0. NOTIFY is not a queue. | Amazon SQS (new AWS service); in-cluster Redis with a Go job library (new dependency). |
| 9 | Load testing | **Free load testing only**: the suite of #175, with no paid load-testing service or paid test runs. | Paid load-generation services. |
| 10 | Observability | **Grafana Cloud Free** for metrics, logs and dashboards; traces in #117. | Paid APM; self-hosted stack on the single node. |

## Consequences

- Multi-replica is turned on only after fan-out (#184), cross-pod access changes (#185), shared limits (#183), PgBouncer (#186), node autoscaling (#188), the schema gate (#178) and sync memory bounds (#182) are merged; #189 then sets `sync.fanout: postgres` together with `replicaCount` (the chart keeps `off` and 1 replica until then).
- PostgreSQL remains the only source of truth; every cross-pod message is a hint that can be lost and is healed by `seq`. Hints are signed with a key derived from `JWT_SECRET`, since any session of the database may `NOTIFY` (#356); an unsigned one is dropped like a lost one. Each pod checks its rooms against `documents.last_seq` every 5 s, which bounds how long a lost hint (a pod crash inside its 15 ms flush interval, a full NOTIFY queue) can delay an update; a graceful shutdown sends its pending hints first (#355). A room that is busy on the database never holds up the hints of other documents (#354), and the hints waiting on a pod are bounded in memory: 8 MiB of queued items, counted as what they hold, plus an inbox of at most 1,024 payloads (#361). Pods that reject each other's hints (a `JWT_SECRET` rotation mid-rollout, clocks more than a minute apart) still exchange updates through the 5 s check, but not cursors or presence, until they agree again; a hint replayed within its minute by a session with database access repeats no update, but can briefly show a stale cursor to a client that joined meanwhile.
- The NOTIFY queue is one per PostgreSQL server, shared by all its databases, and is freed only when every listening session has read past a notification. Prod and dev share one RDS instance, so a dev session that runs `LISTEN` and then idles in a transaction fills prod's queue as well. Watch `fanout_queue_usage` in `sync_stats` (alert above 0.5); separating dev's database server removes the coupling.
- Each app pod holds one extra direct connection (LISTEN) on top of its pool; count it against RDS `max_connections` with PgBouncer's server pool.
- Per-document throughput stays bounded by the room goroutine (one write transaction at a time); all writes of one owner serialise on the owner's row lock (#33).
- The micro RDS instance is expected to saturate on the write path between the 25K and 50K tiers; the report states the measured tier instead of resizing.
- Numbers in #176 are estimates; #175's tiers replace them with measurements.

## State of the work items (2026-12-16)

Done (closed): #175, #177, #178, #179, #180, #181, #182, #183, #186, #187, #188, #191, #192. In review: #184 (this PR). Remaining: #185 (access changes across pods), #189 (replicas, HPA, PDB), #190 (record option A and run the tiers), #193 (job table), #117 (traces).
