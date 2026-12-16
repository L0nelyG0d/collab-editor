# Load testing: 1K to 100K users

A k6 suite that simulates real users of the editor at the seven tiers of
`final-project-requirements.md` §2.6 and `rules.md` §7, plus a local smoke
tier. Protocol virtual users (VUs) sign up or log in, browse and search the
REST API and edit over the binary WebSocket sync protocol; at the same time
real headless Chromium users (`k6/browser`) log in through the UI, type, and
wait for a collaborator's edit, which measures Core Web Vitals under load.
No health endpoint is benchmarked. Results go into [REPORT.md](REPORT.md).

| File | What it is |
|---|---|
| `run.sh` | One command per tier: `run.sh <tier> [base-url]` |
| `k6/main.js` | Scenarios, the four personas, the browser user, thresholds, the summary |
| `k6/lib.js` | Shared helpers: REST client with the session cookie, WebSocket sync client, metrics |
| `k6/config.js` | Tiers, parameters, Little's Law and the safety switch (no k6 imports) |
| `k6/yjs.js` | Hand-written Yjs updates the editor can render (no k6 imports) |
| `k6/coalesce.js` | The editor's batching of keystrokes into one UPDATE per window, and its rate (no k6 imports) |
| `plan.mjs` | Prints the plan of a run, or the tier table below (Node) |
| `compose.local.yml` | Compose override for local runs (trusted proxies, see "Rate limits") |
| `cleanup.sql` | Deletes one run's accounts and documents ("Cleaning up a run") |
| `tools/sample.mjs` | Samples CPU, memory, PostgreSQL connections and k6's live counters during a run |
| `tools/report.mjs` | REPORT.md rows and SVG graphs from `summary.json` and the samples |
| `results/` | The local runs of REPORT.md (other runs stay git-ignored) |
| `test/` | `node --test` unit tests; CI runs them in the `frontend` job, and `cleanup.test.mjs` against PostgreSQL in the `backend` job (it needs `psql` and `TEST_DATABASE_URL`, and skips without them) |
| `../../.github/workflows/loadtest.yml` | Free, manual runs in GitHub Actions ("Free runs") |

## Quick start: smoke tier on a laptop

1. Start the app with the rate limits keyed per simulated user:

   ```sh
   scripts/compose-env.sh
   docker compose -f docker-compose.yml -f docs/load-testing/compose.local.yml up --build -d
   ```

   Or without the image: build the frontend (`cd frontend && npx vite build`)
   and run the backend with `STATIC_DIR=frontend/dist TRUSTED_PROXIES=127.0.0.1/32,::1/128
   EXTERNAL_APIS=mock` and the usual `DATABASE_URL`, `JWT_SECRET` and `APP_ENV=development`.
2. Run the smoke tier (100 users, about 20 concurrent, 1 browser, about 8 minutes):

   ```sh
   docs/load-testing/run.sh smoke http://localhost:8080
   ```

`run.sh` uses `k6` from `PATH` if there is one (k6 v2.4 or later, with the
browser module), otherwise the official image
`grafana/k6:2.4.0-with-browser`, pinned by digest, on the host network so
that `localhost` is the host's. On Docker Desktop (macOS, Windows) the host
network differs: install k6 locally, or use
`BASE_URL=http://host.docker.internal:8080` for protocol-only runs
(`BROWSER_VUS=0`); Chromium treats that name as an insecure origin.

The exit code is 0 when every threshold passed, 99 when one failed (or a
production run stopped itself on errors), 107 when the run was refused
before it started (a bad parameter or the safety switch; run.sh and a direct
`k6 run` both exit 107), and 108 when setup stopped it (the target is not a
development server, see "Safety switch", or a seed step failed). The
end-of-run summary lists every metric with ✓/✗ and prints a ready row for
REPORT.md; the full summary is in `results/<tier>-<time>/summary.json`
(git-ignored).

## One command per tier

| Tier | Command (target: the base URL of the system under test) |
|---|---|
| smoke | `docs/load-testing/run.sh smoke http://localhost:8080` |
| 1K | `docs/load-testing/run.sh 1k <base-url>` |
| 5K | `CONFIRM_COST=yes docs/load-testing/run.sh 5k <base-url>` |
| 10K | `CONFIRM_COST=yes docs/load-testing/run.sh 10k <base-url>` |
| 25K | `CONFIRM_COST=yes docs/load-testing/run.sh 25k <base-url>` |
| 50K | `CONFIRM_COST=yes docs/load-testing/run.sh 50k <base-url>` |
| 75K | `CONFIRM_COST=yes docs/load-testing/run.sh 75k <base-url>` |
| 100K | `CONFIRM_COST=yes docs/load-testing/run.sh 100k <base-url>` |

Against anything but a local URL add `ALLOW_PROD=yes`. Tiers 25K and up need
several load generators; see "Running on AWS".

## Parameters

Every parameter is an environment variable; the tier only sets defaults.
`node docs/load-testing/plan.mjs --run` prints the resulting plan (run.sh
prints it before it starts).

| Variable | Default | Meaning |
|---|---|---|
| `TIER` | `smoke` | `smoke`, `1k`, `5k`, `10k`, `25k`, `50k`, `75k`, `100k` (run.sh's first argument) |
| `BASE_URL` | `http://localhost:8080` | Target, without a trailing path (run.sh's second argument) |
| `USERS` | the tier's number | Active users in the peak window; also the number of accounts used |
| `SESSION` | `10m` (smoke `2m`) | Mean session length W; each session varies by ±20 % |
| `PEAK_WINDOW` | `60m` (smoke `10m`) | The window in which every active user starts one session |
| `ARRIVAL_RATE` | `USERS / PEAK_WINDOW` | New sessions per minute (λ); overrides the two above |
| `RAMP_UP` | `10m` (smoke `1m`) | Linear ramp of the arrival rate from 0 to λ |
| `HOLD` | `20m` (smoke `4m`) | Time at λ; keep it above `SESSION` to reach steady state |
| `BROWSER_VUS` | 2, 5, 10, 20, 30, 40, 50 (smoke 1) | Chromium users, from the end of the ramp-up to the end |
| `PERSONAS` | `reader=60,editor=25,power=10,heavy=5` | Weights, normalised to 100 % |
| `SCENARIOS` | `all` | `protocol` or `browser` to split a run over several generators |
| `SEED_DOCS` | L / 50, 5 to 2,000 | Shared documents readers open and editors co-edit |
| `SEED_DOCS_PER_OWNER` | `50` | Seed documents per seed account (at most 100, the per-user limit); all rooms of one owner share that owner's write lock (REPORT.md, log #1) |
| `SEED_PARAGRAPHS` | `12` | Generated paragraphs written into each new seed document |
| `TYPING_CPM` | `200` | Keystrokes per minute of the editor and heavy personas |
| `COALESCE_MS` | `300` | The editor's batching window (#181): a typist's first key opens it, and every key typed in it goes out as one UPDATE when it closes, so at most one UPDATE per window per typing user. `0` sends one UPDATE per keystroke, as the editor did before #181 (more UPDATEs than tier `1k`'s plan, so `CONFIRM_COST` applies) |
| `THINK_SCALE` | `1` | Multiplies every think time, dwell and pause; at least 0.05 (0.3 for quick smoke checks; above smoke it raises the rate, so `CONFIRM_COST` applies) |
| `RUN_ID` | random | Account prefix `lt<RUN_ID>`; a fixed one reuses accounts and seed documents. 1 to 12 characters a-z, 0-9 locally; a production run needs exactly 12 hex characters (`openssl rand -hex 6`), the only form `cleanup.sql` accepts |
| `CLIENT_IP_SPOOF` | `1` | Send one `X-Forwarded-For` address per session on local runs (see "Rate limits"); always off on a production run |
| `LOADTEST_PASSWORD` | `load-test-password-1` (local runs only) | Password of the generated accounts; a production run requires a random value of 20 or more characters |
| `MOCK_EXTERNAL` | `1` | `1` keeps metered third-party APIs out of the run ("External APIs"); `0` (live) needs `CONFIRM_COST=yes` |
| `CONFIRM_COST` | unset | `yes` to run above the 1K tier |
| `ALLOW_PROD` | unset | `yes` to load a URL that is not local, or a target without `APP_ENV=development` |
| `LOCAL_HOSTS` | unset | Comma-separated host names that count as local (compose services) |
| `K6_OUT` | unset | A k6 output, for example `experimental-prometheus-rw` for Grafana |
| `SHARD` | unset | `i/n`: run shard i of n, 1/n of every scenario (VUs, browsers and arrivals), on one of n generators; run.sh passes it to k6 as `--execution-segment` flags. k6 ignores `K6_EXECUTION_SEGMENT` as a variable, so run.sh refuses it |
| `K6_ARGS` | unset | Extra k6 flags, for example `--verbose` |
| `K6_ADDRESS` | unset | Opens k6's REST API there (for example `127.0.0.1:6565`) for `tools/sample.mjs` |
| `K6_RUNNER`, `K6_IMAGE` | auto, pinned image | `local` or `docker`, and the image to use |
| `RESULTS_DIR` | `results/<tier>-<time>` | Where the summary JSON goes |

The thresholds below are parameters too.

## Personas

Each protocol persona is its own `ramping-arrival-rate` scenario (tagged
`persona`), so its share of the sessions is exact and its metrics can be
filtered. One iteration is one user session: the account `lt<run>u<n>` signs
up (a fresh `RUN_ID`) or logs in (a reused one), calls `/api/me`, does the
persona's work with think times of 3 to 10 s until its session time is up,
and logs out. Sessions take accounts in turn, so a tier touches each of its
`USERS` accounts once before any repeats.

| Persona | Weight | What one session does |
|---|---:|---|
| reader | 60 % | Lists documents, opens a shared seed document (GET, then the sync socket: STATE frames up to SYNC_DONE), announces presence every 15 s, stays 60 to 180 s receiving others' edits, goes back to the list, opens another |
| editor | 25 % | Opens a shared seed document with general access "editor" (half the time) or one of its own (created if it has none), types bursts of 20 to 60 keystrokes at `TYPING_CPM`, batched as the editor does (one UPDATE per `COALESCE_MS` window, about 1.5 keys each at the defaults), waits for every ACK, pauses 10 to 40 s; 30 % of bursts start a new paragraph |
| power | 10 % | Searches the list with `?q=` every 2 to 6 s, opens a third of the results (document, members, versions), looks at the trash one time in six |
| heavy | 5 % | On its own document: types a paragraph, saves a version, lists versions, opens one and restores it (one UPDATE, as the editor does), turns general access on and off, adds, lists and removes a member, duplicates the document and deletes the copy for good; keeps at most 40 versions |
| browser | `BROWSER_VUS` | Real Chromium: registers two users over the API and shares a new document, logs in through the login form, opens the document from the dashboard, types a sentence, waits for "Saved", lets the second user write a paragraph over the sync socket and waits until it shows (`collab_visible_ms`), reloads (both edits must still be there), then opens a seed document that protocol VUs write |

The weights are configurable with `PERSONAS`; the behaviour constants are
`BEHAVIOUR` in `k6/config.js`.

Setup creates `SEED_DOCS` shared documents per run (50 per seed account,
under the limit of 100 documents per user) with `SEED_PARAGRAPHS` generated
paragraphs; even ones have general access "editor", odd ones "viewer". With
the default L / 50 a room holds about 30 readers and 3 to 4 typists.

**Real sync protocol.** The WebSocket client in `k6/lib.js` speaks
`_docs/plan.md`'s protocol: it sends the session cookie, counts the STATE
bytes up to SYNC_DONE (`ws_join_ms`, `ws_state_bytes`), sends UPDATE frames
with a message id and waits for the ACK (`ws_ack_ms`), counts UPDATE and
AWARENESS broadcasts from others, and records COMPACT_REQUEST. Updates are
real Yjs v1 updates (`k6/yjs.js`): a writer adds `paragraph` elements to the
TipTap body (`Y.XmlFragment "default"`) and types into its own last
paragraph, so the browser renders what protocol VUs write. `test/yjs.test.mjs`
checks them against the editor's own `yjs` and `y-protocols`, byte for byte
where Yjs writes the same thing.

**Batching, as the editor.** Since #181 the editor does not send a keystroke
at once: its first local change opens a 300 ms window, and when the window
closes everything typed in it goes out as one merged UPDATE (`CollabProvider`
in `frontend/src/collab/provider.ts`; it also closes the window early on size,
a hidden page, COMPACT and disconnect). The protocol VUs do the same
(`KeyCoalescer` in `k6/coalesce.js`, window `COALESCE_MS`): the keys of a
window become one Yjs update, so a typing user sends at most one UPDATE per
window. At 200 keystrokes a minute the gap between keys is 150 to 450 ms, so
a window holds 1.5 keys on average (`keysPerWindow()` in `k6/coalesce.js`)
and an editor sends about a third fewer UPDATEs than one per key; faster
typing or a longer window batches more. `ws_updates_sent` counts the UPDATE
frames and `ws_keys_sent` the keystrokes in them; `ws_ack_ms` is still one
UPDATE to its ACK, so "Saved" shows up to one window plus the ACK after a
key. The browser users run the real editor and batch by themselves.
`test/coalesce.test.mjs` checks the window against the editor's default and
the batched updates against the editor's `yjs`.

**Limits of the protocol VUs.** They do not answer COMPACT_REQUEST (they
never decode the document, so they cannot send its full state); the server
asks the next writer after another 200 rows, and browser users answer as
usual. Seed documents written only by protocol VUs therefore keep a longer
update log than real ones, which makes joins somewhat heavier: a
conservative error. Presence carries a user but no cursor, so the editor's
one cursor AWARENESS per window is not modelled either. The accounts and
documents stay in the database after the run: on a shared database delete
them with `cleanup.sql` ("Cleaning up a run").

## External APIs

`final-project-requirements.md` §2.6 asks for sandbox or mock switches for
metered external APIs, so a load test never runs up a third-party bill or
breaks a provider's terms. Today the app calls no external API (§2.5 is
open): the backend's only outbound HTTP client is its own health check, and
the frontend's Content-Security-Policy limits `connect-src` to `'self'`. The
switch exists now so the §2.5 integrations are born behind it:

- **Suite:** `MOCK_EXTERNAL=1` (default). The browser users count every
  request the page sends to a host other than the target
  (`browser_external_requests`, threshold 0), so a frontend that starts
  calling a third party directly fails the run. `MOCK_EXTERNAL=0` (live
  calls) counts as a paid run and needs `CONFIRM_COST=yes`. Protocol VUs
  only ever call `BASE_URL`.
- **Server (contract for §2.5):** every client of a metered API reads
  `EXTERNAL_APIS` once at start-up: `mock` (the default whenever
  `APP_ENV=development`) answers with deterministic fakes, with a fixed
  delay from `EXTERNAL_MOCK_LATENCY_MS` so timeouts and circuit breakers
  are still exercised; `sandbox` uses the provider's test mode and keys;
  `live` is production only. The Quick start sets `EXTERNAL_APIS=mock`
  in both forms (`compose.local.yml` and the backend command), and so does
  the GitHub Actions workflow; the app reads no such variable yet, since
  it calls no metered API. A production run sets
  `sandbox` or `mock` for the test window (paid runs, step 1) and the owner
  checks the provider's dashboard after it.

## Little's Law: users, VUs and requests per second

Every active user starts one session of length W in the peak window T, so
sessions arrive at λ = users / T and, by Little's Law L = λW, the number of
concurrent sessions (protocol VUs) is L = users × W / T. With W = 10 min and
T = 60 min, L = users / 6. Request rates follow from the persona behaviour
per concurrent VU (estimates from `estimate()` in `k6/config.js`, with the
editor's batching: one UPDATE per `COALESCE_MS` window; the run measures the
real values):

| Persona | HTTP requests per minute per VU | Sync UPDATEs per minute per VU |
|---|---:|---:|
| reader | 1.35 | 0 (receives broadcasts) |
| editor | 0.55 | 43 (65 at one UPDATE per key) |
| power | 24.4 | 0 |
| heavy | 17.4 | 44 (65 at one UPDATE per key) |

Generated by `node docs/load-testing/plan.mjs`:

| Tier | Active users | Sessions/min (λ) | Concurrent VUs (L = λW): protocol + browser | Target HTTP req/s | Target sync UPDATE/s | One UPDATE per key (`COALESCE_MS=0`, before #181) |
|---|---:|---:|---:|---:|---:|---:|
| smoke | 100 | 10.0 | 20 + 1 | 2 | 4 | 6 |
| 1k | 1,000 | 16.7 | 167 + 2 | 12 | 36 | 54 |
| 5k | 5,000 | 83.3 | 833 + 5 | 59 | 180 | 270 |
| 10k | 10,000 | 166.7 | 1,667 + 10 | 118 | 361 | 540 |
| 25k | 25,000 | 416.7 | 4,167 + 20 | 295 | 902 | 1,351 |
| 50k | 50,000 | 833.3 | 8,333 + 30 | 591 | 1,805 | 2,702 |
| 75k | 75,000 | 1,250.0 | 12,500 + 40 | 886 | 2,707 | 4,053 |
| 100k | 100,000 | 1,666.7 | 16,667 + 50 | 1,181 | 3,610 | 5,404 |

Every UPDATE is one database transaction that locks the owner's account
(`storeUpdate` in `backend/sync.go`), and every UPDATE on a shared document
is broadcast to everyone in that room, so the UPDATE column, not the HTTP
one, is the expected bottleneck. Every UPDATE also gets one ACK, so batching
cuts the planned UPDATEs, ACKs, database transactions and room broadcasts by
the same third at every tier (the last two columns); the keystrokes, the HTTP
requests and the socket joins stay the same. REPORT.md's runs before #235
sent one UPDATE per key and are measured against the old column. Sign-ups and logins cost one bcrypt hash
each at λ per second (28 per second at 100K).

## Thresholds

A crossed threshold fails the run (exit code 99). All are parameters.

| Metric | Default | Variable | Why |
|---|---|---|---|
| `http_req_failed` | rate < 1 % | `ERROR_RATE_MAX` | Expected statuses (409 on register, 401 on login while signing in) are not failures |
| `http_req_duration{kind:api}` | p95 < 500 ms, p99 < 1500 ms | `P95_MS`, `P99_MS` | Every API request but register and login |
| `http_req_duration{kind:auth}` | p95 < 2000 ms | `AUTH_P95_MS` | bcrypt makes register and login slow by design |
| `ws_join_ms` | p95 < 1000 ms | `WS_JOIN_P95_MS` | Socket open to SYNC_DONE: the time until a document shows |
| `ws_ack_ms` | p95 < 300 ms | `WS_ACK_P95_MS` | UPDATE (one batching window of keystrokes) to its ACK: one committed transaction |
| `ws_errors` | rate < 1 % | `ERROR_RATE_MAX` | Sockets closed by the server, join or ACK timeouts |
| `session_failed` | rate < 1 % | `ERROR_RATE_MAX` | Sessions that could not sign in or open their document |
| `checks` | rate > 99 % | `CHECKS_MIN` | Status checks of every step |
| `browser_web_vital_lcp` | p95 < 2500 ms | `LCP_P95_MS` | Core Web Vitals "good" |
| `browser_web_vital_fcp` | p95 < 1800 ms | `FCP_P95_MS` | Core Web Vitals "good" |
| `browser_web_vital_inp` | p95 < 200 ms | `INP_P95_MS` | Core Web Vitals "good": the delay of the browser user's clicks and keystrokes (login, open, type) under load; k6 reports it when the page is left (reload, next page) |
| `browser_external_requests` | count < 1 (with `MOCK_EXTERNAL=1`) | `MOCK_EXTERNAL` | Any request of the page to another host than the target |
| `browser_ui_errors` | rate < 1 % | `UI_ERROR_RATE_MAX` | Browser iterations with a failed step (timeout, missing text) or a console error |
| `collab_visible_ms` | p95 < 2000 ms | `COLLAB_P95_MS` | A collaborator's edit visible in the browser |

### First-visit bytes (bundle budget, #192)

LCP depends on what the first visit downloads, and the app pods serve those files. CI checks the gzip sizes after every build (`scripts/bundle-budget.mjs`, job `frontend`) and fails above the budget:

| Group | Size on 2026-12-14 | Budget |
|---|---|---|
| Initial: everything `index.html` loads (entry, React vendor, CSS) | 94.33 KB | 104 KB |
| Largest lazy chunk (`vendor-prosemirror`, editor route) | 76.36 KB | 84 KB |
| Total JS and CSS, precached by the PWA on the first visit | 284.73 KB | 314 KB |

Hashed assets are served with `Cache-Control: public, max-age=31536000, immutable` and `index.html` with `no-cache` (`backend/static_test.go`), so a repeat visit downloads only `index.html`.

## Safety switch

`k6/config.js` runs in k6's init stage, so a refused run sends no request,
whether it was started by run.sh or by `k6 run` directly:

- Above the 1K tier it needs `CONFIRM_COST=yes`, whatever the tier name:
  more users, concurrent sessions or browsers than tier `1k`, or a planned
  rate above tier `1k`'s defaults (`estimate()` in `k6/config.js`: HTTP
  requests, sync UPDATEs and socket joins per second, so a lower
  `THINK_SCALE`, a higher `TYPING_CPM`, `COALESCE_MS=0` or a heavier
  `PERSONAS` mix counts),
  or a longer `RAMP_UP` plus `HOLD` than tier `1k`'s 30 minutes, or more
  setup than tier `1k`'s 5 seed documents and 60 seed UPDATEs
  (`SEED_DOCS` times `SEED_PARAGRAPHS`).
  `THINK_SCALE` below 0.05 is refused outright (0 would loop without a
  pause).
- On a production run (`ALLOW_PROD=yes`, or a URL that is not local) the
  error thresholds `http_req_failed`, `ws_errors` and `session_failed`
  have `abortOnFail` with a one-minute `delayAbortEval`: once one of them
  fails, k6 stops the run (exit code 99) instead of keeping the load on
  real users for the rest of `HOLD`. Local runs keep going, so a saturated
  stack is recorded to the end. Because k6 can switch thresholds off from
  outside the script, a production run refuses `--no-thresholds` and
  `--config`/`-c` in `K6_ARGS`, `K6_NO_THRESHOLDS` and `K6_CONFIG` (exit
  107); run.sh passes `K6_ARGS` to k6 so k6 checks it too.
- A base URL that is not local needs `ALLOW_PROD=yes`. Local means
  `localhost`, `*.localhost`, `127.0.0.0/8` and `::1` in dotted form, plus
  the exact host names in `LOCAL_HOSTS` (for example `LOCAL_HOSTS=app` for
  a compose service, or `host.docker.internal` on Docker Desktop).
  Everything else counts as production, because the only cloud environment
  of this project is production: single-label names (the production
  Service is called `collab-editor`, so a pod in the cluster would reach it
  as `http://collab-editor`), private ranges and integer IPv4 forms.
- A URL is not enough: `kubectl port-forward` or an SSH tunnel to
  production lands on `localhost:8080`, the default `BASE_URL`. So before
  setup writes anything, it sends `POST /api/logout` without a session
  (stores nothing) and looks at the cleared session cookie: the server sets
  its `Secure` attribute (and names it `__Host-session`, #294) unless it
  runs with `COOKIE_SECURE=false`, or with `APP_ENV=development` and no
  `COOKIE_SECURE` (`backend/main.go`). A target whose cookie is `Secure`,
  or that sets no session cookie at all, stops the run with exit code 108
  unless `ALLOW_PROD=yes`. Local stacks run with `APP_ENV=development` (Quick
  start, compose and the GitHub Actions workflow all do).

## Rate limits

The server limits register to 10 per client address and login to 30 failed
or in-flight attempts per address per 15 minutes (`backend/ratelimit.go`):
a successful login gives its attempts back, so logins with the right
password are not counted once they finish. The ingress limits each address
to 50 requests per second (`ingress.rateLimit`). One load generator is one
address, so:

- **Locally** (and in the GitHub Actions workflow) the suite sends one
  `X-Forwarded-For` address per session (10.x.y.z, from a hash), and the
  local stack trusts the generator: `compose.local.yml` trusts Docker's
  networks and loopback; a bare backend needs
  `TRUSTED_PROXIES=127.0.0.1/32,::1/128`. Without it every session after
  the tenth gets 429 (counted in `rate_limited`) and `session_failed` fails
  the run. `CLIENT_IP_SPOOF=0` turns the header off.
- **On production** the suite never sends the header (a production run
  forces `CLIENT_IP_SPOOF` off), and generator addresses must not be added
  to production's `TRUSTED_PROXIES`. The load balancer is internet-facing,
  so a generator reaches it from its public or NAT address, not from its
  subnet: trusting a private range changes nothing, and trusting public AWS
  addresses, which are reassigned once an instance stops, would let whoever
  gets one next choose their own login rate-limit key if the entry were
  left behind.

  What stops a paid tier on production is creating accounts, not logging
  in. A run with a new `RUN_ID` creates its accounts through the API. A
  production run always sets `RUN_ID`, so `signIn(true)` tries to log in
  first, and each new account costs one failed login (401; 30 per address
  per window) and one registration (10 per address per window), while a 1K
  run starts about 17 sessions a minute. Logging in to accounts that
  already exist is bounded only by about 30 logins in flight per address
  (QA of #183: 120 sequential successful logins from one address all
  answered 200; 60 at once, 30 answered 200 and 30 answered 429). So a
  production run needs its accounts created before the run without the
  API (not built yet; the suite of #175 registers through the API). It
  does not need raised app limits: production keeps today's values (#176
  section 3).

  Production also keeps its edge limit of 50 / 100 per address and Traefik
  replica (#187). Both load-test overlays are refused for `collab-prod`, by
  `scripts/deploy-eks.sh` (by name and by `loadTest: true`) and by the
  chart (by `loadTest: true` and by the edge values):
  `deploy/helm/collab-editor/values-loadtest.yaml` raises the app limits
  (`RATE_LIMIT_WINDOW`, `LOGIN_LIMIT_*`, `REGISTER_LIMIT_PER_IP`, #183),
  `values-loadtest-edge.yaml` the edge limit (`ingress.rateLimit`, #187).
  `collab-dev` runs either overlay on its own host (`dev.collabeditor.com`);
  any other namespace needs its own `loadtest*.` hosts and its own runtime
  secret and database (#242, `_docs/deploy.md` "Load-test window"), so it
  never gets production traffic or production data. Whether the paid tiers run against
  production at 50 / 100 per address or against such a namespace is an
  owner decision.

## Load generators

Measured in the local runs of REPORT.md (k6 v2.4, this suite, default think
times, `tools/sample.mjs`): about 2.2 MiB of memory and 0.07 % of a vCPU per
protocol VU (1,750 VUs: 3.8 GiB, 1.0 to 1.3 vCPU). With 50 % headroom one
`c7i.4xlarge` (16 vCPU, 32 GiB) carries about 8,000 protocol VUs (memory
bound). A browser VU is a Chromium tab: about 0.25 vCPU and 270 MiB on
average, with bursts of a full vCPU while a page loads, so plan 1 vCPU and
1 GiB each, 15 per `c7i.4xlarge` (one vCPU left for k6). Keep generators in the target's region
(ap-southeast-2) so latency and data transfer are the system's, not the
internet's.

| Tier | Protocol VUs | Browser VUs | Generators |
|---|---:|---:|---|
| smoke | 20 | 1 | a laptop |
| 1k | 167 | 2 | 1 × c7i.xlarge |
| 5k | 833 | 5 | 1 × c7i.2xlarge |
| 10k | 1,667 | 10 | 1 × c7i.4xlarge |
| 25k | 4,167 | 20 | 1 × c7i.4xlarge (protocol) + 2 × c7i.4xlarge (browser) |
| 50k | 8,333 | 30 | 2 + 2 × c7i.4xlarge |
| 75k | 12,500 | 40 | 2 + 3 × c7i.4xlarge |
| 100k | 16,667 | 50 | 3 + 4 × c7i.4xlarge |

### Running on AWS

Pick a fresh `RUN_ID` and password once per run, outside the repository,
and give the same two values to every generator so they share accounts and
seed documents. A production run refuses the repository's default password
and a missing `RUN_ID`; `run.sh` passes both to Docker by name, so the
password does not show in the host's process list.

```sh
# once per run (keep both until cleanup.sql has run):
export RUN_ID="$(openssl rand -hex 6)" LOADTEST_PASSWORD="$(openssl rand -base64 24)"
# protocol generator i of n (k6 splits the arrival rate exactly):
SCENARIOS=protocol CONFIRM_COST=yes ALLOW_PROD=yes SHARD="$i/$n" \
  docs/load-testing/run.sh 100k https://<target>
# browser generator j of m:
SCENARIOS=browser CONFIRM_COST=yes ALLOW_PROD=yes SHARD="$j/$m" \
  docs/load-testing/run.sh 100k https://<target>
```

Start one generator first and the rest after its `setup:` log line, so the
seed documents are created once (setup is idempotent with a fixed `RUN_ID`).
`K6_OUT=experimental-prometheus-rw` with `K6_PROMETHEUS_RW_SERVER_URL` sends
the k6 metrics to the same Grafana as the app's, which REPORT.md needs.

### Cleaning up a run

Every run leaves accounts `lt<RUN_ID>u<n>`, `s<n>`, `b<n>` and `c<n>`, their
documents (seed documents with general access "editor" or "viewer",
"Browser N" documents shared with a second account) and their versions.
`cleanup.sql` deletes exactly those names (`lt`, the run, one kind letter,
digits) and everything they own, in one transaction. Because it finds the
accounts by name, it accepts only a `RUN_ID` of exactly 12 hex characters,
which no real account shares by chance, and any other value fails with a
non-zero exit and deletes nothing. Without `commit=yes` it only prints the
counts and the first and last account by creation time; check that both
fall within the run before you delete:

```sh
psql "$DATABASE_URL" -v run_id="$RUN_ID" -f docs/load-testing/cleanup.sql                # dry run
psql "$DATABASE_URL" -v run_id="$RUN_ID" -v commit=yes -f docs/load-testing/cleanup.sql  # delete
```

On production the database is only reachable from the cluster, for example
`kubectl run lt-cleanup --rm -i --image postgres:16 --env DATABASE_URL=...`
with the app's connection string. `run.sh` prints this command at the end of
every `ALLOW_PROD=yes` run. It is the last step of every paid run (below).

## Free runs: what each tier measures without paying

Two places run the suite for free, and neither touches AWS:

- **Locally** with the Quick start stack: backend, PostgreSQL 16 in Docker,
  k6 and Chromium in Docker, all on one machine. REPORT.md's numbers come
  from a 4-vCPU, 15 GiB machine.
- **GitHub Actions**, workflow `Load test (manual, in-runner stack)`
  (`.github/workflows/loadtest.yml`). Started by hand only (Actions, Run
  workflow: tier, shards, compressed, browser VUs); never on push or pull
  request. Every shard is one `ubuntu-latest` runner (4 vCPU, 16 GiB; free
  and unmetered for this public repository, at most 20 jobs at a time and 6
  hours per job) that builds the backend and the frontend, starts them with
  `APP_ENV=development` and `EXTERNAL_APIS=mock` next to a `postgres:16`
  service, and runs its share of the tier against `http://localhost:8080`.
  It has no cloud credentials, refuses any other `BASE_URL`, and uploads
  `summary.json`, `samples.csv` (CPU, memory, connections, throughput),
  `timeline.svg`, the k6 metrics as `metrics.csv.gz` (one row per sample,
  importable into Grafana through a CSV data source) and the REPORT row
  as artifacts kept 14 days; the run's page shows the rows.

**Time-compressed tiers.** A real tier runs 10-minute sessions in a 60-minute
window, 30 minutes of load. Both free places use `SESSION=3m PEAK_WINDOW=18m
RAMP_UP=2m HOLD=4m` instead (the workflow's `compressed` input): by Little's
Law L = λW, scaling W and T by the same 0.3 keeps the concurrency L, so the
VUs, the persona mix and every per-VU rate are the tier's, and a run takes
about 10 minutes. What changes: sessions start 3.3 times as often, so
sign-ups and logins (bcrypt) run 3.3 times as fast as in the real tier, a
conservative error, and the run is too short to show slow leaks.

**Pod-equivalent shards.** One runner carries about the 5K tier cleanly
(REPORT.md). For larger tiers the workflow runs N shards, each with its own
app, its own database and 1/N of the tier (`SHARD=i/N`, k6 execution
segments; the N shards together run exactly the tier's VUs): one
shard is what one of N app replicas would carry. That measures the per-pod
part honestly (sockets, rooms, memory, CPU and latency per pod, the
browser's Web Vitals at that per-pod load). It does not measure what the N
pods share: one PostgreSQL instance taking all N shards' writes, cross-pod
sync (#184), the ingress and the load balancer. Those are extrapolated with
Little's Law from the plan (`node docs/load-testing/plan.mjs`): the database
must take the tier's whole sync UPDATE/s and sign-ins/s, which REPORT.md
compares with what one shard's PostgreSQL used per UPDATE. An extrapolated
number is labelled as such in REPORT.md; it is not a measured 100K run.

| Tier | Free: where and how | Measured for free | Extrapolated (not measured) | Paid AWS run (estimate, "Cost per tier") |
|---|---|---|---|---:|
| smoke | laptop or Actions, 1 shard | everything | nothing | $0 |
| 1k | laptop or Actions, 1 shard, compressed | everything at the tier's concurrency (167 + 2 VUs), on one machine | the real 30-minute hold; production network, ALB and RDS | ≈ $0.25 |
| 5k | laptop or Actions, 1 shard, compressed | everything (833 + 5 VUs), on one machine | as 1k | ≈ $0.50 |
| 10k | Actions, 2 shards (a 4-vCPU laptop saturates: REPORT.md) | per pod at 5K each, all thresholds | one database for both halves (361 UPDATE/s), cross-pod sync | ≈ $1.40 |
| 25k | Actions, 8 shards (521 + 2-3 VUs each) | per pod at about 3K each | one database at 902 UPDATE/s, 8 pods' sync fan-out, the ingress | ≈ $4.10 |
| 50k | Actions, 16 shards (521 + 1-2 VUs each) | per pod at about 3K each | one database at 1,805 UPDATE/s, 16 pods, the ingress | ≈ $5.80 |
| 75k | Actions, 16 shards (781 + 2-3 VUs each) | per pod at about 4.7K each | one database at 2,707 UPDATE/s, 16 pods, the ingress | ≈ $7.80 |
| 100k | Actions, 16 shards (1,042 + 3-4 VUs each) | per pod at about 6.3K each | one database at 3,610 UPDATE/s, 16 pods, the ingress | ≈ $10.10 |

From 10k up a single machine cannot hold the tier's protocol VUs, its
browsers and the app at once, so only the paid run (or a bigger machine)
measures the shared database and network. The workflow's runs are free;
the owner decides which paid tiers, if any, to buy.

## Cost per tier (AWS)

Estimates for one run of a tier (about 45 minutes, billed as one hour),
ap-southeast-2 on-demand list prices of late 2026; check them in the AWS
Pricing Calculator before approving. Generators: c7i.xlarge about $0.23 an
hour, c7i.2xlarge $0.45, c7i.4xlarge $0.90 (Spot is usually 60 to 70 % less).
"Target scale-up" is an assumption of what the app needs at that tier for
the hour (extra EKS nodes and a larger RDS class than the current
`db.t4g.micro`); replace it with what the runs show. Load balancer capacity
units and in-region data transfer stay under $0.10 an hour at 100K.

| Tier | Generators | Target scale-up (assumed) | Estimate per run |
|---|---|---|---:|
| smoke | laptop | none | $0 |
| 1k | $0.23 | none | ≈ $0.25 |
| 5k | $0.45 | none | ≈ $0.50 |
| 10k | $0.90 | 2 nodes, db.t4g.large: ≈ $0.45 | ≈ $1.40 |
| 25k | 3 × $0.90 | 4 × m7i.xlarge, db.r7g.large: ≈ $1.35 | ≈ $4.10 |
| 50k | 4 × $0.90 | 6 × m7i.xlarge, db.r7g.xlarge: ≈ $2.20 | ≈ $5.80 |
| 75k | 5 × $0.90 | 8 × m7i.xlarge, db.r7g.2xlarge: ≈ $3.30 | ≈ $7.80 |
| 100k | 7 × $0.90 | 10 × m7i.xlarge, db.r7g.2xlarge: ≈ $3.80 | ≈ $10.10 |

Database class, owner decision on #190 (2026-12-16, option A, $0 extra):
every tier runs on `db.t4g.micro`; the RDS part of the scale-up column above
is not bought. REPORT.md records the tier where the database breaks and why:
RDS CPU, CPU credit balance and connections per tier (CloudWatch), the
slowest statements from `pg_stat_statements` and the slow-statement log
(250 ms, `_docs/deploy.md`, "Database parameters"). The run that saturates
the database is stopped there; note that T4g instances run in unlimited
credit mode, so a long run at high CPU can add surplus-credit charges.

All seven tiers once: about $30, plus a rerun of each tier whose fixes are
measured before/after. `rules.md` keeps the project on the AWS Free Plan with
approval before cloud changes, so none of these runs starts without the
owner's approval.

## Paid runs for the owner

Not started by #175. Each needs the owner's approval and the steps above:

1. Decide where the run goes (see "Rate limits"): against production,
   whose app limits and edge limit stay as they are (both load-test
   overlays are refused for `collab-prod`), or against another namespace
   with a route and the edge overlay of #187 for the test window. Create
   the run's accounts before the run without the API. Set `EXTERNAL_APIS=sandbox` or `mock` once
   §2.5 integrations exist ("External APIs"). Never add generator
   addresses to `TRUSTED_PROXIES`.
2. Run `1k` from one c7i.xlarge in ap-southeast-2 against the target of
   step 1 (`ALLOW_PROD=yes`, a fresh `RUN_ID` and `LOADTEST_PASSWORD`); record the
   row in REPORT.md and check the generator sizing assumptions.
3. Run `5k` and `10k`, scaling the node group and RDS class as the 1K run
   suggests.
4. Run `25k`, `50k`, `75k` and `100k` with the generator fleets above, with
   HPA and replicas enabled first (`_docs/updates.md`, section A).
5. Fill in REPORT.md, the bottleneck log and the before/after graphs, then
   close the load-test window if one was opened (`_docs/deploy.md`) and
   scale down.
6. Delete every run's accounts and documents with `cleanup.sql` and its
   `RUN_ID` ("Cleaning up a run"), and check that its dry run then counts 0.

## How this suite was validated

The tier runs of 2026-12-13 (1k, 5k and 10k, time-compressed, with sampling)
and how to repeat them are in REPORT.md. A local run as there:

```sh
node docs/load-testing/tools/sample.mjs /tmp/samples.csv --pg-container <postgres container> &
SESSION=3m PEAK_WINDOW=18m RAMP_UP=2m HOLD=4m CONFIRM_COST=yes K6_ADDRESS=127.0.0.1:6565 \
  RESULTS_DIR=docs/load-testing/results/local-5k docs/load-testing/run.sh 5k http://localhost:8080
kill %1; mv /tmp/samples.csv docs/load-testing/results/local-5k/
node docs/load-testing/tools/report.mjs row docs/load-testing/results/local-5k
```

The red-team findings #197 to #200 were checked the same day against a
local backend: a backend without `APP_ENV=development` (a stand-in for a
port-forward to production) stopped setup with exit code 108 before any
write; a host that sets no session cookie did the same; an `ALLOW_PROD=yes`
run with `ERROR_RATE_MAX=0` stopped itself after 1m02s with exit code 99;
`cleanup.sql` deleted exactly one run's accounts, documents, versions and
memberships and kept a real account named like a different run (`ltabcu1`
for run `ab`).

Earlier validation of #175:

On 2026-12-13, locally, no cloud resource involved:

- `node --test docs/load-testing/test/*.test.mjs`: the Yjs updates decode
  with the editor's `yjs` 13.6 and `y-protocols` (paragraphs, typing,
  concurrent writers converging, a byte-for-byte match with Yjs's own
  encoding), and the tier table, parameters and safety switch.
- The docker compose image could not be built in the validation sandbox (its
  build cannot reach the Go module proxy through the sandbox's TLS proxy), so
  the stack was the same binary and frontend run directly: the backend built
  with `go build`, the frontend with `vite build` served through
  `STATIC_DIR`, PostgreSQL 16 and `TRUSTED_PROXIES=127.0.0.1/32,::1/128`.
  `docker compose config` accepts `compose.local.yml`.
- `run.sh smoke http://localhost:18175` with the default smoke parameters
  (100 users, 20 concurrent protocol VUs, 1 browser VU, 5 minutes) through
  `grafana/k6:2.4.0-with-browser`: exit code 0, every threshold passed,
  0 failed requests, 0 of 61 sockets with errors, 44 protocol sessions and 5
  browser iterations, 1,994 acknowledged UPDATEs, API p95 2.6 ms, `ws_ack_ms`
  p95 3 ms, LCP p95 531 ms, FCP p95 120 ms, `collab_visible_ms` p95 58 ms,
  0 UI errors, and no 429 or 5xx in the server log over all local runs.
- A 50-VU protocol run (`ARRIVAL_RATE=50 SESSION=60s BROWSER_VUS=0`) passed
  too; it gave the per-VU sizing in "Load generators".
- The safety switch: `TIER=5k` without `CONFIRM_COST=yes` and
  `BASE_URL=https://example.kz` without `ALLOW_PROD=yes` both stop k6 in its
  init stage with exit code 107 and no request.
- Thresholds fail the run: with `LCP_P95_MS=1` the same smoke run (as a
  non-root user, through the pinned image) ended with exit code 99, and while
  the browser scenario was being written a failing step made
  `browser_ui_errors` cross its threshold.
