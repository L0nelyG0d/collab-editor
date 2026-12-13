# Load-test report

Results of the suite in this folder ([README.md](README.md)) for the seven
tiers of `final-project-requirements.md` §2.6. A row is filled only from a
real run: the end of every run prints its row; DB CPU and connections, the
replica count and the cost come from the Grafana dashboards and the AWS bill
of that run. The paid tiers wait for the owner's approval (README.md, "Paid
runs for the owner").

## Environment of each run

| Tier | Date | Commit (deployed SHA) | Target (URL, nodes, pod limits, RDS class) | Generators | `RUN_ID` | Notes |
|---|---|---|---|---|---|---|
| smoke | 2026-12-13 | branch of #175 | local: one backend process, PostgreSQL 16, no limits | laptop, k6 2.4.0 in Docker | random | validation run, not a tier |
| 1k | | | | | | |
| 5k | | | | | | |
| 10k | | | | | | |
| 25k | | | | | | |
| 50k | | | | | | |
| 75k | | | | | | |
| 100k | | | | | | |

## Results

Latencies in milliseconds. Achieved RPS is k6's `http_reqs` rate over the
whole run, ramp-up included; the steady-state rate is on the dashboard.
Sync ACK p95 is `ws_ack_ms`: a keystroke until it is stored. LCP and FCP are
the browser VUs' p95 under load. The error rate is `http_req_failed`; socket
errors (`ws_errors`) go in the notes when they are not 0.

| Tier | Target users | Concurrent VUs (browser + protocol) | Achieved RPS | API p50 / p95 / p99 | Sync ACK p95 | LCP / FCP p95 | Error rate | DB CPU / connections (peak) | Pod replicas (HPA min–max, peak) | Cost of the run |
|---|---:|---:|---:|---|---:|---|---:|---|---|---:|
| smoke (local) | 100 | 1 + 24 | 1.3 | 1 / 2 / 5 | 3 | 537 / 129 | 0.00 % | not measured (local) | 1 process | $0 |
| 1k | 1,000 | 2 + 167 planned | | | | | | | | |
| 5k | 5,000 | 5 + 833 planned | | | | | | | | |
| 10k | 10,000 | 10 + 1,667 planned | | | | | | | | |
| 25k | 25,000 | 20 + 4,167 planned | | | | | | | | |
| 50k | 50,000 | 30 + 8,333 planned | | | | | | | | |
| 75k | 75,000 | 40 + 12,500 planned | | | | | | | | |
| 100k | 100,000 | 50 + 16,667 planned | | | | | | | | |

Thresholds of every run (README.md, "Thresholds"): API p95 < 500 ms and
p99 < 1500 ms, login/register p95 < 2000 ms, join p95 < 1000 ms, ACK
p95 < 300 ms, errors < 1 %, LCP p95 < 2500 ms, FCP p95 < 1800 ms, UI errors
< 1 %, collaborator edit visible p95 < 2000 ms. Note here any tier that
passed only with changed thresholds, and which.

## Dashboards

For each tier, export or screenshot into `docs/load-testing/img/<tier>-*.png`
and link here: request rate and latency, sync updates and joins, pod CPU and
memory with the replica count, RDS CPU, connections and commit latency, and
the k6 metrics (`K6_OUT`, README.md, "Running on AWS").

| Tier | Graphs |
|---|---|
| 1k | |
| 5k | |
| 10k | |
| 25k | |
| 50k | |
| 75k | |
| 100k | |

## Bottleneck and tuning log

One entry per bottleneck found, in the order found. Prove each fix with the
same tier before and after (metric, graph, commit).

| # | Tier where it appeared | Symptom (metric, graph) | Cause | Fix (issue, commit) | Before → after |
|---|---|---|---|---|---|
| 1 | | | | | |

Expected candidates, to confirm or rule out with data (README.md, "Little's
Law"): one database transaction per keystroke that locks the owner's row
(`storeUpdate`), broadcast fan-out in busy rooms, rooms and rate limits kept in
one pod's memory (the chart runs one replica today), the 256 MiB pod limit
with whole documents queued on join, bcrypt CPU at sign-up and login peaks,
PostgreSQL connections per pod, and `GET /api/documents` returning every
document without paging.
