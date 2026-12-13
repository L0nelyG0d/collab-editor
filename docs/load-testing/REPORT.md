# Load-test report

Results of the suite in this folder ([README.md](README.md)) for the seven
tiers of `final-project-requirements.md` §2.6. Every number below comes from
a real run unless it is marked **extrapolated**. The free runs (README.md,
"Free runs") were made on 2026-12-13 on one machine; the paid AWS tiers wait
for the owner's decision (README.md, "Paid runs for the owner"), so their
rows hold the plan and the extrapolation, not measurements.

## Environment of the local runs

| Item | Value |
|---|---|
| Machine | 4 vCPU (Intel Xeon 2.1 GHz), 15 GiB, Linux; everything below on this one machine |
| App | backend of this branch built with Go 1.26 (`go build`), one process, `APP_ENV=development`, `TRUSTED_PROXIES=127.0.0.1/32,::1/128`, frontend built with Vite and served through `STATIC_DIR`; database pool at its default (pgxpool: 4 connections on 4 CPUs) unless noted |
| Database | `postgres:16` (16.16) in Docker, default settings (`max_connections` 100, `shared_buffers` 128 MB), a fresh database for every run |
| Generator | `run.sh` with `grafana/k6:2.4.0-with-browser` (pinned digest), protocol VUs and headless Chromium in one container on the host network |
| Suite | branch `issue-175-load-tests` from `43d1208` (this PR); `SEED_DOCS_PER_OWNER` and the plan in `summary.json` were added for these runs and change no request. The smoke row was re-run at `17a2f38` with the tier's defaults (not compressed), so that it has an export too |
| Time compression | `SESSION=3m PEAK_WINDOW=18m RAMP_UP=2m HOLD=4m` (README.md, "Free runs"): the tier's concurrency L and per-VU behaviour, about 10 minutes per run |
| Sampling | `tools/sample.mjs` every 5 s: CPU and memory of app, PostgreSQL, k6 and Chromium from `/proc`, PostgreSQL connections, k6's live counters |
| Cost | $0; no AWS, no external API (`MOCK_EXTERNAL=1`, the app calls none) |

Each run's exports are in [`results/`](results/): `summary.json` (k6's full
end-of-test summary with the plan), `summary.txt` (the printed summary),
`samples.csv`, `exit.txt` (exit code, run time, count of 429 and 5xx lines
in the app log) and `timeline.svg`. Rows and graphs are regenerated with
`node docs/load-testing/tools/report.mjs` (row, timeline, tiers, compare).

## Results

Latencies in milliseconds, p95 unless noted. Throughput is the mean over the
hold, from k6's live counters; the number in brackets is `plan.mjs`'s
Little's Law target. Join is socket open to SYNC_DONE, ACK a keystroke until
it is stored. LCP, FCP and INP are the browser users' p95 under load. Errors
are `http_req_failed` and `ws_errors`. One app process, so the pod replica
count is 1 for every local run.

| Tier | Target users | Concurrent VUs: browser + protocol (peak; plan) | HTTP req/s (plan) | Sync UPDATE/s (plan) | API p50 / p95 / p99 | Auth p95 | Join / ACK p95 | LCP / FCP / INP p95 | HTTP / socket errors | DB CPU / connections (peak) | Pod replicas | Cost | Thresholds |
|---|---:|---|---:|---:|---|---:|---|---|---|---|---|---:|---|
| smoke (local, uncompressed) | 100 | 1 + 23 (20) | 1.7 (1.9) | 6 (6) | 1.4 / 3.5 / 5.9 | 112 | 6 / 4 | 558 / 134 / 40 | 0.00 % / 0.00 % | 0.02 cores / 4 | 1 process | $0 | **pass** |
| 1k (local, compressed) | 1,000 | 2 + 175 (167) | 12.9 (14.3) | 49 (54) | 1.2 / 2.8 / 6.0 | 85 | 24 / 5 | 556 / 180 / 41 | 0.00 % / 0.00 % | 0.09 cores / 4 | 1 process | $0 | **pass** |
| 5k (local, compressed) | 5,000 | 5 + 859 (833) | 65.0 (71.3) | 246 (270) | 1.4 / 11.4 / 37.4 | 139 | 90 / 18 | 1,294 / 482 / 152 | 0.00 % / 0.00 % | 0.37 cores / 4 | 1 process | $0 | **pass** |
| 10k (local, compressed, 10 browsers) | 10,000 | 10 + 1,748 (1,667) | 117.1 (142.6) | 396 (540) | 54.7 / 388.9 / 648.0 | 608 | 13,270 / 2,129 | 3,230 / 1,358 / 381 | 0.00 % / 1.89 % | 0.53 cores / 4 | 1 process | $0 | fail: LCP, INP, join, ACK, socket errors |
| 10k (local, compressed, 2 browsers) | 10,000 | 2 + 1,746 (1,667) | 124.6 (142.6) | 481 (540) | 3.1 / 180.7 / 314.7 | 241 | 547 / 306 | 1,352 / 389 / 80 | 0.00 % / 0.02 % | 0.51 cores / 4 | 1 process | $0 | fail: ACK p95 306 > 300 only |
| 25k | 25,000 | 20 + 4,167 planned | 295 planned | 1,351 planned | not run | | | | | **extrapolated:** about 1.4 cores | **extrapolated:** at least 2 pods | ≈ $4.10 (paid) | not run |
| 50k | 50,000 | 30 + 8,333 planned | 591 planned | 2,702 planned | not run | | | | | **extrapolated:** about 2.8 cores | **extrapolated:** at least 4 pods | ≈ $5.80 (paid) | not run |
| 75k | 75,000 | 40 + 12,500 planned | 886 planned | 4,053 planned | not run | | | | | **extrapolated:** about 4.1 cores | **extrapolated:** at least 6 pods | ≈ $7.80 (paid) | not run |
| 100k | 100,000 | 50 + 16,667 planned | 1,181 planned | 5,404 planned | not run | | | | | **extrapolated:** about 5.5 cores | **extrapolated:** at least 7 pods | ≈ $10.10 (paid) | not run |

Diagnostic runs at the same 10k tier (2 browsers), one change each, for the
bottleneck log below:

| Run | Change | API p95 | Join / ACK p95 | Socket errors | DB CPU / connections | Thresholds |
|---|---|---:|---|---:|---|---|
| `local-10k-b2` | none (baseline) | 180.7 | 547 / 306 | 0.02 % | 0.51 cores / 4 | fail: ACK |
| `local-10k-b2-pool16` | `pool_max_conns=16` in `DATABASE_URL` | 123.2 | 934 / 2,212 | 0.53 % | 0.66 cores / 16 | fail: ACK |
| `local-10k-b2-owners` | `SEED_DOCS_PER_OWNER=1`: the same 34 shared rooms, each owned by its own account | 70.1 | 168 / 63 | 0.00 % | 0.49 cores / 4 | **pass** |

**Largest tier that runs cleanly on this machine:** 5k (833 protocol VUs and
its 5 browsers): every threshold passed with headroom (API p95 11 ms, ACK
p95 18 ms, LCP p95 1.3 s, INP p95 152 ms), no 429 or 5xx. At 10k the first
saturation appeared, from two causes measured apart:

- **Generator and host:** with the tier's 10 Chromium users the machine ran
  at 3.9 to 4.0 of its 4 cores through the hold (Chromium bursts of up to 2
  cores, k6 1.6, app 1.3, PostgreSQL 0.5), so the browsers' LCP (3.2 s) and
  INP (381 ms) and the server's join and ACK times all crossed their
  thresholds. This is the load generator sharing the machine with the
  server, not a server limit: with 2 browsers LCP fell to 1.35 s and INP to
  80 ms. A 10k run with its 10 browsers needs a second machine (the
  workflow's 2 shards, or a paid generator).
- **Server:** with 2 browsers only `ws_ack_ms` failed (p95 306 ms, p99
  2.95 s) at the same CPU. The diagnostic runs show why: bottleneck #1.

No tier above 10k was run: the machine was already saturated, and the rule
for these runs was to stop at the first saturation. 25k to 100k need the
workflow's shards (free, per pod) or a paid run (shared database).

**Extrapolations (labelled, not measured).** In `local-10k-b2-owners`,
PostgreSQL used about 1.0 core per 1,000 sync UPDATEs a second at its peak
(0.49 cores at about 490 UPDATE/s plus 127 HTTP req/s); the DB CPU column
scales that to each tier's planned UPDATE rate. The app process used about
1.2 cores and 180 MiB for 1,750 concurrent sessions, so a pod with today's
256 MiB limit holds about 2,400 sessions (#182), which gives the minimum
pod counts above (16,667 sessions at 100k: at least 7 pods and about 12
cores of app CPU). Both assume the per-UPDATE cost stays flat as tables grow
and that bottleneck #1 is fixed; the shared database, cross-pod sync (#184)
and the ingress are exactly what a paid run would measure.

Thresholds of every run (README.md, "Thresholds"): API p95 < 500 ms and
p99 < 1500 ms, login/register p95 < 2000 ms, join p95 < 1000 ms, ACK
p95 < 300 ms, errors < 1 %, LCP p95 < 2500 ms, FCP p95 < 1800 ms, INP
p95 < 200 ms, UI errors < 1 %, collaborator edit visible p95 < 2000 ms, no
request to another host. No run changed a threshold.

## Graphs

Exported from the k6 summaries and the sampler with `tools/report.mjs`
(SVG). OpenTelemetry traces and dashboards depend on #117 (blocked on the
package decision) and the per-pod sync and pool stats on #191; until then
these graphs, the k6 summaries and the app's JSON request logs are the
evidence. A paid run adds Grafana panels through `K6_OUT` (README.md,
"Running on AWS"); the workflow uploads `metrics.csv.gz` for the same.

- Tiers side by side: [results/tiers.svg](results/tiers.svg)
- Before and after for bottleneck #1: [results/bottleneck-owner-lock.svg](results/bottleneck-owner-lock.svg)
- One run over time (CPU per process, throughput, VUs, PostgreSQL
  connections, p95 since the start):
  [1k](results/local-1k/timeline.svg),
  [5k](results/local-5k/timeline.svg),
  [10k, 10 browsers](results/local-10k/timeline.svg),
  [10k, 2 browsers](results/local-10k-b2/timeline.svg),
  [10k, pool 16](results/local-10k-b2-pool16/timeline.svg),
  [10k, owners spread](results/local-10k-b2-owners/timeline.svg)

![p95 latency and throughput by tier](results/tiers.svg)

![10k before and after](results/bottleneck-owner-lock.svg)

![10k with 2 browsers over time](results/local-10k-b2/timeline.svg)

## Bottleneck and tuning log

One entry per bottleneck found, in the order found. A fix is proven with the
same tier and command before and after.

| # | Tier where it appeared | Symptom (metric, graph) | Cause | Fix (issue, commit) | Before → after |
|---|---|---|---|---|---|
| 1 | 10k (local) | `ws_ack_ms` p95 306 ms, p99 2.95 s while CPU had room for the app; join p95 547 ms ([graph](results/bottleneck-owner-lock.svg)) | Every keystroke is one transaction that locks the document owner's `users` row (`lockUsage`, `FOR NO KEY UPDATE`) and sums the owner's whole storage (`usageSQL`: every document and version) under that lock (`storeUpdate`, `backend/sync.go`). All writes to all rooms of one owner run one after another; the suite's 34 shared rooms belonged to one seed account, as a team's shared folder would. | Cause proven: the same rooms spread over 34 owners (`SEED_DOCS_PER_OWNER=1`) passed. Code fix: #180 (O(1) owner storage check, fewer round trips), with #181 (coalesce updates on the client). Rerun `local-10k-b2` after #180 merges. | ACK p95 306 → 63 ms, join p95 547 → 168 ms, API p95 181 → 70 ms (diagnostic, not yet a code fix) |
| 2 | 10k (local) | A larger pool made #1 worse: ACK p95 306 → 2,212 ms, socket errors 0.02 → 0.53 % ([graph](results/local-10k-b2-pool16/timeline.svg)) | More connections only add waiters on the same row lock, each holding a connection. Production runs the same default (4 connections; its `DATABASE_URL` sets no `pool_max_conns`). | Do not raise the pool (#177) or add PgBouncer (#186) before #180; then size the pool from #191's acquire-wait stats. | 306 → 2,212 ms (change rejected) |
| 3 | 10k (local, 10 browsers) | Machine at 3.9-4.0 of 4 cores; LCP p95 3.2 s, INP 381 ms, join p95 13 s, 1.9 % socket errors ([graph](results/local-10k/timeline.svg)) | Load generator (k6 1.6 cores, Chromium bursts to 2 cores) on the same host as the server. Not a server limit. | Generator sizing (README.md, "Load generators"): a separate machine for the browsers above 5k; the workflow's shards for free runs. | with 2 browsers: LCP 3,230 → 1,352 ms, INP 381 → 80 ms |
| 4 | 10k (local), extrapolated to 100k | App memory 180 MiB at 1,750 sessions in one process ([graph](results/local-10k-b2/timeline.svg)) | Per-socket buffers and rooms in one pod; production's limit is 256 MiB, about 2,400 sessions. | #182 (bound sync memory per pod), #189 (replicas and HPA), #184 (cross-pod sync) | measured once; recheck per shard in the workflow |

Candidates that did not show at these sizes, to recheck at 25k and up with
the workflow or a paid run: bcrypt CPU at sign-in peaks (auth p95 241 ms at
9 sign-ins a second, 3.3 times the real 10k rate), `GET /api/documents`
without paging (#179; the power users' list calls stayed inside the API p95
above), the in-memory login and register limits with several pods (#183),
the ingress (#187), and the schema DDL at pod start (#178).
