# 2. Load testing, explained

What load testing is, what every word means, which tests exist in this repository, how to run them, how to read the output, and what the results were. Facts come from `docs/load-testing/README.md`, `docs/load-testing/REPORT.md`, `docs/load-testing/k6/` and `.github/workflows/loadtest.yml` (read 2026-12-17, main at `81df6c9`).

## What a load test is

A load test pretends to be many users at once and measures how the system copes: how fast it answers, how many requests fail, and where it starts to struggle. Here the "fake users" are run by **k6**, a load-testing tool, plus a few real **headless Chrome** browsers. They log in, browse, open documents and type over the real sync protocol, exactly as the editor does.

## The words, in plain language

| Term | Plain meaning | Where it shows up here |
|---|---|---|
| **Virtual user (VU)** | One simulated person run by k6. It follows a script: log in, do things, wait, log out. | "protocol VUs" (scripted HTTP + WebSocket) and "browser VUs" (real Chromium tabs) |
| **Active users / tier** | How many different people use the app in the busiest hour. The tiers are 1K, 5K, 10K, 25K, 50K, 75K, 100K (plus a small "smoke"). | `TIER`, `USERS` |
| **Session** | One visit: from login to logout. Default length W = 10 minutes. | `SESSION` |
| **Concurrency (concurrent users)** | How many people are using it **at the same moment**. Not the same as active users: 10,000 users in an hour with 10-minute visits means about 1,667 at once. | "Concurrent VUs" column |
| **Little's Law** | The formula that links them: *people at once = arrival rate × visit length* (L = λ × W). With W = 10 min and a 60-min window, concurrency = users ÷ 6. | `k6/config.js`, `plan.mjs` |
| **Arrival rate (λ)** | New sessions starting per minute. | `ARRIVAL_RATE` |
| **Peak window (T)** | The time in which every active user starts one session (60 min). | `PEAK_WINDOW` |
| **Throughput** | How much work gets done per second. | "HTTP req/s", "Sync UPDATE/s" |
| **RPS (requests per second)** | Throughput counted in HTTP requests. | `http_reqs` rate |
| **UPDATE/s** | Live edits stored per second (each is one database transaction). This is the expected bottleneck, more than HTTP. | `ws_updates_sent` |
| **Latency / response time** | How long one action takes, e.g. from sending a request to getting the answer. | `http_req_duration`, `ws_ack_ms`, `ws_join_ms` |
| **Percentile (p50, p95, p99)** | Sort all timings from fastest to slowest. **p50** (the median) is the middle one: half were faster. **p95**: 95 % were faster, 5 % slower. **p99**: only 1 in 100 was slower. p95/p99 show what the unlucky users feel; averages hide them. | every latency column |
| **Error rate** | Share of requests or sockets that failed (timeouts, 5xx, closed sockets). | `http_req_failed`, `ws_errors`, `session_failed` |
| **Threshold** | A pass/fail line, e.g. "API p95 must stay under 500 ms". One crossed threshold fails the whole run (exit code 99). | `k6/main.js`, table below |
| **Check** | A small yes/no test inside the script, e.g. "status is 200". | `checks` (must pass > 99 %) |
| **Ramp-up** | Slowly increasing the load from zero to full, so the system warms up instead of being hit all at once. Default 10 min. | `RAMP_UP` |
| **Hold / steady state** | Keeping the full load for a while to see if the system stays stable. Default 20 min. | `HOLD` |
| **Think time** | Pauses a VU takes between actions (3-10 s), like a real person reading. | `THINK_SCALE` |
| **Persona** | A type of user with its own behaviour: reader, editor, power, heavy. | `PERSONAS` |
| **Smoke test** | A tiny run (100 users) to check the test and app work at all. | tier `smoke` |
| **Stress test** | Raising load step by step until something breaks, to find the limit. The tiers 1K → 100K are used this way ("stop at the first saturation"). | REPORT.md |
| **Soak test** | Running a normal load for many hours to find slow leaks (memory growth). **Not done here**: the free runs are about 10 minutes, too short to show slow leaks. | README "Free runs" |
| **Spike test** | A sudden jump in users. **No spike scenario exists in this suite.** The closest thing is the reconnect wave the sync memory tests simulate in Go tests (`TestSyncJoinWaveMemoryBounded`). | backend tests |
| **Saturation** | A resource is fully busy (CPU at 100 %, all connections taken), so work queues up and latency climbs. | REPORT "10k" rows |
| **Bottleneck** | The one thing that saturates first and limits everything else. | REPORT "Bottleneck log" |
| **Time compression** | Making a tier's run shorter (3-min sessions in an 18-min window) while keeping the same concurrency, so it takes about 10 minutes instead of 45. | `compressed` input |
| **Shard** | Splitting one tier across several machines; each runs 1/N of the users. | `SHARD=i/n`, workflow `shards` |
| **Load generator** | The machine that runs k6 and the browsers. If it is too weak, it, not the app, becomes the bottleneck. | README "Load generators" |
| **Join (ws_join_ms)** | Time from opening the WebSocket to `SYNC_DONE`: how long until a document appears. | threshold p95 < 1000 ms |
| **ACK (ws_ack_ms)** | Time from sending an UPDATE to the server's confirmation that it is stored ("Saved"). | threshold p95 < 300 ms |
| **Core Web Vitals: LCP, FCP, INP** | Browser speed scores. **FCP** (First Contentful Paint): first thing drawn. **LCP** (Largest Contentful Paint): main content drawn. **INP** (Interaction to Next Paint): delay after a click or keystroke. | browser VUs |
| **collab_visible_ms** | Time until a collaborator's edit shows in the browser. | threshold p95 < 2000 ms |
| **Exit code** | 0 = all thresholds passed; 99 = a threshold failed; 107 = refused before start (bad parameter or safety switch); 108 = setup stopped (target is not a dev server, or seeding failed). | `run.sh` |

## What exists in this repository

| File | Role |
|---|---|
| `docs/load-testing/run.sh` | One command per tier: `run.sh <tier> [base-url]` |
| `docs/load-testing/k6/main.js` | Scenarios, the four personas, the browser user, thresholds, summary |
| `docs/load-testing/k6/lib.js` | REST client with cookie, WebSocket sync client, custom metrics |
| `docs/load-testing/k6/config.js` | Tiers, parameters, Little's Law, the safety switch |
| `docs/load-testing/k6/yjs.js`, `coalesce.js` | Real Yjs updates and the editor's 300 ms keystroke batching |
| `docs/load-testing/plan.mjs` | Prints the plan (VUs, rates) for a run or all tiers |
| `docs/load-testing/compose.local.yml` | Docker Compose override for local runs |
| `docs/load-testing/tools/sample.mjs` | Samples CPU, memory, DB connections every 5 s during a run |
| `docs/load-testing/tools/report.mjs` | Builds REPORT rows and SVG graphs from results |
| `docs/load-testing/cleanup.sql` | Deletes one run's test accounts and documents |
| `docs/load-testing/results/` | Saved local runs (summary, samples, timeline graphs) |
| `docs/load-testing/test/` | Unit tests for the suite (run in CI) |
| `.github/workflows/loadtest.yml` | Free, manual runs inside GitHub Actions runners |

### The personas (what each fake user does)

| Persona | Share | What one session does |
|---|---:|---|
| reader | 60 % | Lists documents, opens a shared document, watches others' edits 60-180 s, opens another |
| editor | 25 % | Types bursts of 20-60 keys at 200 keys/min (batched like the editor), waits for every ACK, pauses |
| power | 10 % | Searches every 2-6 s, opens results, members, versions, trash |
| heavy | 5 % | Types, saves/restores versions, toggles link access, adds/removes members, duplicates and deletes |
| browser | 1-50 VUs | Real Chromium: logs in through the form, types, waits for "Saved", waits to see a collaborator's paragraph, reloads |

### The tiers (generated by `node docs/load-testing/plan.mjs`)

| Tier | Active users | Concurrent VUs (protocol + browser) | Target HTTP req/s | Target sync UPDATE/s |
|---|---:|---:|---:|---:|
| smoke | 100 | 20 + 1 | 2 | 4 |
| 1k | 1,000 | 167 + 2 | 12 | 36 |
| 5k | 5,000 | 833 + 5 | 59 | 180 |
| 10k | 10,000 | 1,667 + 10 | 118 | 361 |
| 25k | 25,000 | 4,167 + 20 | 295 | 902 |
| 50k | 50,000 | 8,333 + 30 | 591 | 1,805 |
| 75k | 75,000 | 12,500 + 40 | 886 | 2,707 |
| 100k | 100,000 | 16,667 + 50 | 1,181 | 3,610 |

### Pass/fail thresholds

| Metric | Must be | Why |
|---|---|---|
| `http_req_failed` | < 1 % | failed HTTP requests |
| `http_req_duration{kind:api}` | p95 < 500 ms, p99 < 1500 ms | API speed (not login) |
| `http_req_duration{kind:auth}` | p95 < 2000 ms | login/register (bcrypt is slow on purpose) |
| `ws_join_ms` | p95 < 1000 ms | time until a document shows |
| `ws_ack_ms` | p95 < 300 ms | time until "Saved" |
| `ws_errors`, `session_failed` | < 1 % | broken sockets, sessions that could not start |
| `checks` | > 99 % | step checks |
| `browser_web_vital_lcp` / `fcp` / `inp` | p95 < 2500 / 1800 / 200 ms | Core Web Vitals "good" |
| `browser_ui_errors` | < 1 % | failed browser steps |
| `collab_visible_ms` | p95 < 2000 ms | collaborator's edit visible |
| `browser_external_requests` | 0 | the page must not call other hosts |

## How to run it

### A. Locally (your laptop) — free

1. Start the app with the load-test settings (rate limits keyed per fake user):
   ```sh
   scripts/compose-env.sh
   docker compose -f docker-compose.yml -f docs/load-testing/compose.local.yml up --build -d
   ```
2. Run the smoke tier (about 8 minutes):
   ```sh
   docs/load-testing/run.sh smoke http://localhost:8080
   ```
3. Bigger tiers need `CONFIRM_COST=yes` above 1k; the compressed form the report used:
   ```sh
   SESSION=3m PEAK_WINDOW=18m RAMP_UP=2m HOLD=4m CONFIRM_COST=yes \
     RESULTS_DIR=docs/load-testing/results/local-5k docs/load-testing/run.sh 5k http://localhost:8080
   ```
4. Optional, record CPU/memory/DB connections while it runs (start before step 3, add `K6_ADDRESS=127.0.0.1:6565` to the run):
   ```sh
   node docs/load-testing/tools/sample.mjs /tmp/samples.csv --pg-container <postgres container> &
   ```
5. Make the report row and graph:
   ```sh
   node docs/load-testing/tools/report.mjs row docs/load-testing/results/local-5k
   ```

`run.sh` uses `k6` from your PATH (v2.4+ with the browser module) or the pinned Docker image `grafana/k6:2.4.0-with-browser`. On macOS Docker Desktop, install k6 locally or use `BASE_URL=http://host.docker.internal:8080` with `BROWSER_VUS=0`. A 4-vCPU laptop runs up to 5k cleanly; at 10k the laptop itself saturates.

### B. GitHub Actions — free, manual

Workflow **"Load test (manual, in-runner stack)"** (`.github/workflows/loadtest.yml`):

1. GitHub → **Actions** → "Load test (manual, in-runner stack)" → **Run workflow**.
2. Pick: `tier` (smoke … 100k), `shards` (1, 2, 4, 8, 16), `compressed` (default on), `browser_vus` (empty = tier default).
3. Each shard is its own `ubuntu-latest` runner with its own app and PostgreSQL, running 1/N of the tier against `http://localhost:8080`. It has no cloud credentials and cannot hit production.
4. When it finishes, open the run page: the report rows are shown there, and each shard uploads an artifact **`loadtest-<tier>-shard-<n>`** (kept 14 days) with `summary.json`, `samples.csv`, `timeline.svg`, `metrics.csv.gz` and the REPORT row.

Suggested shards from the README: 1k/5k → 1 shard; 10k → 2; 25k/50k → 8/16; 75k/100k → 16. Shards measure **per-pod** behaviour honestly but **not** the shared database, cross-pod sync or load balancer: those numbers are extrapolated.

**Status (checked through the GitHub API on 2026-12-17): this workflow has never been run.** No GitHub Actions load-test results exist yet.

### C. Paid run on AWS — needs the owner's approval

Not started. Real generators (`c7i` instances in `ap-southeast-2`) against production or a load-test namespace; estimated ≈ $0.25 (1k) to ≈ $10.10 (100k) per run, about $30 for all tiers. Steps, safety rules and cleanup (`cleanup.sql`) are in `docs/load-testing/README.md` "Paid runs for the owner" and "Running on AWS". The owner decided (#190, option A) to keep the `db.t4g.micro` database for all tiers.

### Safety switch (why a run might refuse to start)

- Above 1k without `CONFIRM_COST=yes` → exit 107.
- Any non-local URL without `ALLOW_PROD=yes` → exit 107.
- A target whose session cookie is `Secure` (a real server, even through a port-forward) → exit 108 unless `ALLOW_PROD=yes`.
- On production runs, error thresholds stop the run after 1 minute of failures.

## How to read the results

After a run, k6 prints a summary with ✓ / ✗ next to each threshold and a ready REPORT row. Files in the results folder:

| File | What to look at |
|---|---|
| `summary.txt` | The printed summary: each metric's avg, p90, p95, max, and ✓/✗ |
| `summary.json` | The same in JSON, plus the run's plan |
| `samples.csv` | Every 5 s: CPU of app/PostgreSQL/k6/browser, memory, DB connections, VUs, HTTP/s, UPDATE/s, running p95s |
| `timeline.svg` | The samples as a graph over time |
| `exit.txt` | Exit code, run time, count of 429/5xx lines in the app log |
| `metrics.csv.gz` | (GitHub runs) every k6 sample, importable into Grafana |

How to judge a run:

1. **Exit code 0** and every line ✓ → pass.
2. Compare **throughput** with the plan (in brackets in REPORT). Much lower means the system could not keep up.
3. Look at **p95 and p99**, not the average. A p99 far above p95 means a few users wait a very long time (a queue or lock).
4. Check **errors** (HTTP and socket) and the 429/5xx count.
5. Open `timeline.svg`: if CPU of the machine is near 100 %, the generator may be the bottleneck, not the app.

## Current results (REPORT.md, local runs of 2026-12-13)

One 4-vCPU, 15 GiB machine; app, PostgreSQL, k6 and Chromium all on it; time-compressed; cost $0.

| Tier | Concurrent VUs (browser + protocol) | HTTP req/s | UPDATE/s | API p50 / p95 / p99 ms | Join / ACK p95 ms | LCP / FCP / INP p95 ms | Errors HTTP / socket | Result |
|---|---|---:|---:|---|---|---|---|---|
| smoke | 1 + 23 | 1.7 | 6 | 1.4 / 3.5 / 5.9 | 6 / 4 | 558 / 134 / 40 | 0 % / 0 % | **pass** |
| 1k | 2 + 175 | 12.9 | 49 | 1.2 / 2.8 / 6.0 | 24 / 5 | 556 / 180 / 41 | 0 % / 0 % | **pass** |
| 5k | 5 + 859 | 65.0 | 246 | 1.4 / 11.4 / 37.4 | 90 / 18 | 1,294 / 482 / 152 | 0 % / 0 % | **pass** |
| 10k (10 browsers) | 10 + 1,748 | 117.1 | 396 | 54.7 / 388.9 / 648.0 | 13,270 / 2,129 | 3,230 / 1,358 / 381 | 0 % / 1.89 % | fail (machine saturated) |
| 10k (2 browsers) | 2 + 1,746 | 124.6 | 481 | 3.1 / 180.7 / 314.7 | 547 / 306 | 1,352 / 389 / 80 | 0 % / 0.02 % | fail: ACK p95 306 > 300 only |
| 25k – 100k | — | — | — | not run | | | | **extrapolated only** |

What it means:

- **Largest clean tier on one machine: 5k.**
- At 10k with 10 browsers the **machine itself** ran out of CPU (3.9-4.0 of 4 cores), so the browsers and the server slowed down together. That is a generator problem, not an app limit.
- At 10k with 2 browsers only the ACK time failed. Cause found (**bottleneck #1**): every keystroke locked the document owner's account row and summed their whole storage, so all writes to one owner's documents queued behind each other. Spreading the rooms over 34 owners passed (ACK p95 306 → 63 ms). Code fixes since then: **#180** (O(1) storage check, one-statement write) and **#181** (keystroke batching). **REPORT.md has no re-run after these fixes**, so the improved 10k number is not measured yet.
- **Bottleneck #2:** a bigger DB pool made it worse (ACK p95 306 → 2,212 ms), because more connections just wait on the same lock.
- **Extrapolations (not measured):** about 1 PostgreSQL core per 1,000 UPDATE/s; one pod with 256 MiB holds about 2,400 sessions; 100k needs at least 7 pods and about 5.5 DB cores. The ADR expects the `db.t4g.micro` database to saturate between 25k and 50k.

Graphs: `docs/load-testing/results/tiers.svg`, `results/bottleneck-owner-lock.svg`, and `results/<run>/timeline.svg`.

## Not confirmed / open

- No GitHub Actions load-test run exists (API check above), and no paid AWS run.
- No re-run of 10k after #180/#181 is recorded in REPORT.md.
- No soak or spike scenario exists in the k6 suite.
- The `K6_OUT=experimental-prometheus-rw` path to Grafana is described in the README but no run using it is recorded.
