// Tiers, parameters, Little's Law and the safety switch of the load test.
// No k6 import: k6 loads it with __ENV, and Node (plan.mjs, the unit tests)
// with process.env, so the plan printed before a run is the plan k6 runs.

import { DEFAULT_COALESCE_MS, keysPerWindow } from './coalesce.js'

/** Persona order, also the order of the user-index interleaving in main.js. */
export const PERSONAS = ['reader', 'editor', 'power', 'heavy']

export const DEFAULT_WEIGHTS = { reader: 60, editor: 25, power: 10, heavy: 5 }

// Tiers: `users` active users in the peak window. A real tier assumes each
// user opens one session of SESSION in a peak window of PEAK_WINDOW, so
// concurrent sessions = users * SESSION / PEAK_WINDOW (Little's Law: L = λW).
const REAL = { session: '10m', peakWindow: '60m', rampUp: '10m', hold: '20m' }
export const TIERS = {
  // 20 concurrent users on a laptop: 100 users, 2-minute sessions, 10-minute window.
  smoke: { users: 100, session: '2m', peakWindow: '10m', rampUp: '1m', hold: '4m', browserVUs: 1 },
  '1k': { ...REAL, users: 1_000, browserVUs: 2 },
  '5k': { ...REAL, users: 5_000, browserVUs: 5 },
  '10k': { ...REAL, users: 10_000, browserVUs: 10 },
  '25k': { ...REAL, users: 25_000, browserVUs: 20 },
  '50k': { ...REAL, users: 50_000, browserVUs: 30 },
  '75k': { ...REAL, users: 75_000, browserVUs: 40 },
  '100k': { ...REAL, users: 100_000, browserVUs: 50 },
}
export const TIER_NAMES = Object.keys(TIERS)

/** The largest tier that runs without CONFIRM_COST=yes. */
export const FREE_TIER = '1k'

// Behaviour of the personas (seconds unless noted). main.js runs exactly
// these; estimate() turns the same numbers into requests per minute.
export const BEHAVIOUR = {
  think: [3, 10], // between page actions
  readDwell: [60, 180], // a reader stays in one document
  burstChars: [20, 60], // an editor types this many keystrokes in a row
  editPause: [10, 40], // then pauses
  newParagraph: 0.3, // chance a burst starts a new paragraph
  sharedDocShare: 0.5, // chance an editor works in a shared seed document
  powerThink: [2, 6], // between searches
  powerOpen: 1 / 3, // chance a search opens a result (document, members, versions)
  powerTrash: 1 / 6, // chance a search also looks at the trash
  awarenessEvery: 15, // presence heartbeat, as y-protocols renews it
}

/** Password of the generated accounts on local runs only; it is in this repository. */
export const DEFAULT_PASSWORD = 'load-test-password-1'
const MIN_PROD_PASSWORD = 20

const DEFAULT_THRESHOLDS = {
  ERROR_RATE_MAX: 0.01, // http_req_failed and ws_errors
  P95_MS: 500, // API requests, password hashing excluded
  P99_MS: 1500,
  AUTH_P95_MS: 2000, // register and login (bcrypt)
  WS_JOIN_P95_MS: 1000, // socket open to SYNC_DONE
  WS_ACK_P95_MS: 300, // UPDATE to ACK (one committed transaction)
  LCP_P95_MS: 2500, // Core Web Vitals "good"
  FCP_P95_MS: 1800,
  INP_P95_MS: 200, // Core Web Vitals "good": the type and click steps under load
  UI_ERROR_RATE_MAX: 0.01, // browser iterations with a failed step or console error
  COLLAB_P95_MS: 2000, // a collaborator's edit visible in the browser
  CHECKS_MIN: 0.99,
}

/** Seconds of a k6-style duration: "90s", "10m", "1h30m", or a bare number of seconds. */
export function seconds(value) {
  const s = String(value).trim()
  if (/^\d+(\.\d+)?$/.test(s)) return Number(s)
  const re = /(\d+(?:\.\d+)?)(h|ms|m|s)/gy
  let total = 0
  let end = 0
  for (let m = re.exec(s); m; m = re.exec(s)) {
    total += Number(m[1]) * { h: 3600, m: 60, s: 1, ms: 0.001 }[m[2]]
    end = re.lastIndex
  }
  if (end === 0 || end !== s.length) throw new Error(`not a duration: "${value}" (use 90s, 10m or 1h30m)`)
  return total
}

/** "reader=60,editor=25,power=10,heavy=5" -> fractions that sum to 1. */
export function parseWeights(value) {
  const w = { reader: 0, editor: 0, power: 0, heavy: 0 }
  if (!value) Object.assign(w, DEFAULT_WEIGHTS)
  else {
    for (const part of value.split(',')) {
      const [name, num] = part.split('=').map((x) => x.trim())
      if (!PERSONAS.includes(name)) throw new Error(`PERSONAS: unknown persona "${name}" (use ${PERSONAS.join(', ')})`)
      const n = Number(num)
      if (!Number.isFinite(n) || n < 0) throw new Error(`PERSONAS: weight of ${name} must be a number >= 0`)
      w[name] = n
    }
  }
  const sum = PERSONAS.reduce((a, p) => a + w[p], 0)
  if (sum <= 0) throw new Error('PERSONAS: at least one weight must be above 0')
  for (const p of PERSONAS) w[p] /= sum
  return w
}

/** LOCAL_HOSTS: extra host names that count as local, such as compose services. */
export function parseLocalHosts(value) {
  if (!value) return []
  return String(value)
    .split(',')
    .map((h) => h.trim().toLowerCase())
    .filter((h) => {
      if (h === '') return false
      if (!/^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/.test(h)) throw new Error(`LOCAL_HOSTS: "${h}" is not a host name`)
      return true
    })
}

/**
 * True for a URL whose host is loopback: localhost, *.localhost, 127.0.0.0/8
 * or ::1, or a name listed in LOCAL_HOSTS. Everything else counts as
 * production, including single-label names (the production Service is
 * "collab-editor"), private ranges and integer IPv4 forms: the project has
 * one cloud environment, and it is production. A port-forward or tunnel to
 * production also lands on localhost, so setup() asks the target as well
 * (checkTarget).
 */
export function isLocalURL(url, localHosts = []) {
  const m = /^(https?|wss?):\/\/([^/:?#@]+|\[[^\]]+\])(:\d+)?(\/|$|\?)/i.exec(url)
  if (!m) throw new Error(`BASE_URL must look like http://host[:port]: "${url}"`)
  const host = m[2].toLowerCase()
  if (host === 'localhost' || host.endsWith('.localhost') || host === '[::1]') return true
  if (localHosts.includes(host)) return true
  const ip = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host)
  return Boolean(ip) && Number(ip[1]) === 127 && ip.slice(2).every((o) => Number(o) <= 255)
}

/**
 * What the target says it is, from the Set-Cookie headers of its answer to
 * POST /api/logout without a session (setup() sends it before any write; it
 * stores nothing). The server clears the session cookie with the Secure
 * attribute, named __Host-session (#294), unless COOKIE_SECURE=false or,
 * with COOKIE_SECURE unset, APP_ENV=development (backend/main.go), so a
 * missing Secure means a development server. Returns "development" or "production";
 * throws when the target is, or may be, production without ALLOW_PROD=yes.
 */
export function checkTarget(env, setCookies) {
  const session = (setCookies || []).map(String).find((c) => /^\s*(__Host-)?session=/.test(c))
  const allowed = env.ALLOW_PROD === 'yes'
  if (!session) {
    if (allowed) return 'production'
    throw new Error(
      'cannot confirm that the target is a development server: POST /api/logout set no session cookie. ' +
        'Is BASE_URL the collab-editor? Without ALLOW_PROD=yes only a server with APP_ENV=development is loaded',
    )
  }
  const secure = session.split(';').some((a) => a.trim().toLowerCase() === 'secure')
  if (!secure) return 'development'
  if (allowed) return 'production'
  throw new Error(
    'refusing to load this target without ALLOW_PROD=yes: it is not running with APP_ENV=development ' +
      '(its session cookie is Secure), so it may be production behind a port-forward or tunnel',
  )
}

function num(env, name, fallback, { min = 0, integer = false } = {}) {
  const v = env[name]
  if (v === undefined || v === '') return fallback
  const n = Number(v)
  if (!Number.isFinite(n) || n < min || (integer && !Number.isInteger(n))) {
    throw new Error(`${name} must be ${integer ? 'a whole number' : 'a number'} >= ${min}, got "${v}"`)
  }
  return n
}

/**
 * MOCK_EXTERNAL: 1 (default) keeps every metered third-party API out of the
 * run (README.md, "External APIs"); 0 allows live calls and counts as a
 * paid run (CONFIRM_COST=yes).
 */
function mockExternal(env) {
  const v = env.MOCK_EXTERNAL === undefined || env.MOCK_EXTERNAL === '' ? '1' : String(env.MOCK_EXTERNAL)
  if (v !== '0' && v !== '1') throw new Error(`MOCK_EXTERNAL must be 1 (mock, the default) or 0 (live), got "${env.MOCK_EXTERNAL}"`)
  return v === '1'
}

/** The lowest THINK_SCALE: 0 would make readers and power users loop without a pause. */
export const THINK_SCALE_MIN = 0.05

/**
 * The plan of a run: tier defaults, then env overrides, then Little's Law.
 * Throws on a bad value or when the safety switch refuses the run.
 */
export function loadConfig(env) {
  const cfg = buildConfig(env)
  checkSafety(env, cfg)
  return cfg
}

function buildConfig(env) {
  const tierName = String(env.TIER || 'smoke').toLowerCase()
  const tier = TIERS[tierName]
  if (!tier) throw new Error(`TIER must be one of ${TIER_NAMES.join(', ')}, got "${env.TIER}"`)

  const baseURL = String(env.BASE_URL || 'http://localhost:8080').replace(/\/+$/, '')
  const localHosts = parseLocalHosts(env.LOCAL_HOSTS)
  const users = num(env, 'USERS', tier.users, { min: 1, integer: true })
  const sessionS = seconds(env.SESSION || tier.session)
  const windowS = seconds(env.PEAK_WINDOW || tier.peakWindow)
  const rampUpS = seconds(env.RAMP_UP || tier.rampUp)
  const holdS = seconds(env.HOLD || tier.hold)
  if (sessionS <= 0 || windowS <= 0 || holdS <= 0) throw new Error('SESSION, PEAK_WINDOW and HOLD must be above 0')
  // Arrival rate λ in sessions per minute: users / window unless set.
  const arrivalPerMin = num(env, 'ARRIVAL_RATE', (users / windowS) * 60, { min: 0 })
  const concurrent = (arrivalPerMin / 60) * sessionS // L = λW
  // SCENARIOS splits a run over several load generators: protocol VUs on
  // some, browsers on others (README.md, "Running on AWS").
  const scenarios = String(env.SCENARIOS || 'all').toLowerCase()
  if (!['all', 'protocol', 'browser'].includes(scenarios)) throw new Error(`SCENARIOS must be all, protocol or browser, got "${env.SCENARIOS}"`)
  const browserVUs = scenarios === 'protocol' ? 0 : num(env, 'BROWSER_VUS', tier.browserVUs, { min: 0, integer: true })
  const weights = parseWeights(env.PERSONAS)

  const personas = {}
  for (const p of PERSONAS) {
    const vus = scenarios === 'browser' ? 0 : concurrent * weights[p]
    personas[p] = {
      weight: weights[p],
      // k6 arrival rates are whole numbers: sessions per hour keeps the
      // precision of small tiers (smoke heavy users: 3 an hour).
      perHour: vus === 0 ? 0 : Math.round(arrivalPerMin * 60 * weights[p]),
      vus,
      preAllocatedVUs: Math.ceil(vus * 1.1) + 1,
      maxVUs: Math.ceil(vus * 1.5) + 5,
    }
  }

  const seedDocs = num(env, 'SEED_DOCS', Math.min(2000, Math.max(5, Math.ceil(concurrent / 50))), { min: 1, integer: true })
  const thresholds = {}
  for (const [k, v] of Object.entries(DEFAULT_THRESHOLDS)) thresholds[k] = num(env, k, v)

  const cfg = {
    tier: tierName,
    baseURL,
    localHosts,
    wsURL: baseURL.replace(/^http/i, 'ws'),
    users,
    sessionS,
    windowS,
    rampUpS,
    holdS,
    arrivalPerMin,
    concurrent,
    browserVUs,
    scenarios,
    personas,
    seedDocs,
    seedParagraphs: num(env, 'SEED_PARAGRAPHS', 12, { min: 0, integer: true }),
    // 50 keeps every seed owner under the default limit of 100 documents and
    // puts many shared rooms behind one owner's account lock (REPORT.md, log #1).
    seedDocsPerOwner: num(env, 'SEED_DOCS_PER_OWNER', 50, { min: 1, integer: true }),
    typingCPM: num(env, 'TYPING_CPM', 200, { min: 1 }),
    // The editor's batching window (#181): at most one UPDATE per window per typist.
    coalesceMs: num(env, 'COALESCE_MS', DEFAULT_COALESCE_MS, { min: 0 }),
    thinkScale: num(env, 'THINK_SCALE', 1, { min: THINK_SCALE_MIN }),
    runID: env.RUN_ID ? String(env.RUN_ID) : '',
    allowProd: env.ALLOW_PROD === 'yes',
    mockExternal: mockExternal(env),
    spoofClientIP: env.CLIENT_IP_SPOOF !== '0',
    password: env.LOADTEST_PASSWORD || DEFAULT_PASSWORD,
    thresholds,
  }
  if (cfg.runID && !/^[a-z0-9]{1,12}$/.test(cfg.runID)) throw new Error('RUN_ID must be 1 to 12 characters a-z, 0-9')
  if (cfg.seedDocsPerOwner > 100) throw new Error('SEED_DOCS_PER_OWNER must be at most 100, the documents limit of one account')
  // Production is never loaded around its rate limits by trusting generator
  // addresses (#198): no X-Forwarded-For there, whatever CLIENT_IP_SPOOF says.
  if (isProductionRun(cfg)) cfg.spoofClientIP = false
  return cfg
}

/** The plan of the free tier with its defaults, the bar for CONFIRM_COST. */
function freeTierLimit() {
  const cfg = buildConfig({ TIER: FREE_TIER })
  const est = estimate(cfg)
  return { ...cfg, durationS: cfg.rampUpS + cfg.holdS, httpPerS: est.httpPerS, updatesPerS: est.updatesPerS, joinsPerS: est.joinsPerS }
}

const fmt1 = (v) => (Math.round(v * 10) / 10).toString()

/**
 * The safety switch. Above the 1K tier (more users, concurrent sessions,
 * browsers, planned HTTP requests, sync UPDATEs or socket joins per second,
 * a longer ramp-up plus hold, or more seed documents or seed UPDATEs than
 * tier 1k's defaults) a run needs
 * CONFIRM_COST=yes; a URL that is not
 * local (isLocalURL) needs ALLOW_PROD=yes. setup() then asks the target
 * itself (checkTarget) before it writes anything.
 */
export function checkSafety(env, cfg) {
  const free = freeTierLimit()
  const over = []
  if (cfg.users > free.users) over.push(`${cfg.users} users`)
  if (cfg.concurrent > free.concurrent + 1e-9) over.push(`${Math.ceil(cfg.concurrent)} concurrent sessions`)
  if (cfg.browserVUs > free.browserVUs) over.push(`${cfg.browserVUs} browsers`)
  // THINK_SCALE, TYPING_CPM and COALESCE_MS change the rate per user, RAMP_UP and HOLD the length.
  const est = estimate(cfg)
  const above = (v, bar) => v > bar * (1 + 1e-9)
  if (above(est.httpPerS, free.httpPerS)) over.push(`~${fmt1(est.httpPerS)} HTTP req/s (1k: ~${fmt1(free.httpPerS)})`)
  if (above(est.updatesPerS, free.updatesPerS)) over.push(`~${fmt1(est.updatesPerS)} sync UPDATE/s (1k: ~${fmt1(free.updatesPerS)})`)
  if (above(est.joinsPerS, free.joinsPerS)) over.push(`~${fmt1(est.joinsPerS)} socket joins/s (1k: ~${fmt1(free.joinsPerS)})`)
  if (cfg.rampUpS + cfg.holdS > free.durationS) over.push(`${(cfg.rampUpS + cfg.holdS) / 60} min of load (1k: ${free.durationS / 60})`)
  // setup() writes the seed documents and their paragraphs (#212).
  if (cfg.seedDocs > free.seedDocs) over.push(`${cfg.seedDocs} seed documents (1k: ${free.seedDocs})`)
  const seedUpdates = cfg.seedDocs * cfg.seedParagraphs
  if (seedUpdates > free.seedDocs * free.seedParagraphs) over.push(`${seedUpdates} seed UPDATEs (1k: ${free.seedDocs * free.seedParagraphs})`)
  if (!cfg.mockExternal) over.push('live external APIs (MOCK_EXTERNAL=0)')
  if (over.length > 0 && env.CONFIRM_COST !== 'yes') {
    throw new Error(
      `refusing to run above the ${FREE_TIER} tier (${over.join(', ')}) without CONFIRM_COST=yes: ` +
        'such a run needs a paid load generator and scales the target; see docs/load-testing/README.md, "Cost"',
    )
  }
  if (!isLocalURL(cfg.baseURL, cfg.localHosts) && env.ALLOW_PROD !== 'yes') {
    throw new Error(
      `refusing to load ${cfg.baseURL} without ALLOW_PROD=yes: only localhost, loopback and LOCAL_HOSTS ` +
        'count as local, and the only cloud environment is production',
    )
  }
  if (isProductionRun(cfg)) {
    // The accounts outlive the run until cleanup.sql: they must not open
    // with a password anyone can read here, and must carry a known RUN_ID.
    const pw = env.LOADTEST_PASSWORD || ''
    if (pw === DEFAULT_PASSWORD || pw.length < MIN_PROD_PASSWORD) {
      throw new Error(
        `a production run needs LOADTEST_PASSWORD: a random value of at least ${MIN_PROD_PASSWORD} characters for this run ` +
          '(for example `openssl rand -base64 24`), not the default in this repository',
      )
    }
    if (!cfg.runID) {
      throw new Error('a production run needs RUN_ID (for example `openssl rand -hex 6`), so cleanup.sql can delete its accounts afterwards')
    }
    // The error-rate thresholds are what stops a failing production run
    // (thresholdsFor, #200). k6 can switch them off from outside the script
    // (--no-thresholds, K6_NO_THRESHOLDS, or a config file), so those are
    // refused here; run.sh passes K6_ARGS to k6 so this check sees it (#210).
    const off = thresholdsOff(env)
    if (off) {
      throw new Error(`a production run keeps its thresholds, which stop it on errors: remove ${off}`)
    }
    // cleanup.sql finds the run's accounts by name (lt<RUN_ID>u<n>), so the
    // name must be one no real account shares by chance (#211).
    if (!PROD_RUN_ID.test(cfg.runID)) {
      throw new Error('a production run needs a RUN_ID of exactly 12 characters 0-9, a-f (`openssl rand -hex 6`): cleanup.sql finds its accounts by name and accepts no other form')
    }
  }
}

/** What in the environment would turn k6's thresholds off (a flag in K6_ARGS, K6_NO_THRESHOLDS, a config file), or ''. */
export function thresholdsOff(env) {
  const flag = String(env.K6_NO_THRESHOLDS || '').trim().toLowerCase()
  if (flag !== '' && flag !== 'false' && flag !== '0') return 'K6_NO_THRESHOLDS'
  if (env.K6_CONFIG) return 'K6_CONFIG (a k6 config file can set noThresholds)'
  for (const arg of String(env.K6_ARGS || '').split(/\s+/)) {
    if (arg === '--no-thresholds' || arg.startsWith('--no-thresholds=')) return '--no-thresholds from K6_ARGS'
    if (arg === '--config' || arg.startsWith('--config=') || /^-c/.test(arg)) return `${arg} from K6_ARGS (a k6 config file can set noThresholds)`
  }
  return ''
}

/** The RUN_ID of a production run, the only form cleanup.sql accepts. */
export const PROD_RUN_ID = /^[0-9a-f]{12}$/

/** True when the run must be treated as a production run (ALLOW_PROD=yes or a URL that is not local). */
export function isProductionRun(cfg) {
  return cfg.allowProd || !isLocalURL(cfg.baseURL, cfg.localHosts)
}

/** How long a production run may fail its error thresholds before it stops itself. */
export const ABORT_DELAY = '1m'

/**
 * k6 thresholds of a run (README.md, "Thresholds"). A crossed threshold
 * fails the run (exit code 99). On a production run the error-rate
 * thresholds also stop it (abortOnFail, after ABORT_DELAY), so a failing
 * run does not keep the load on real users for the rest of HOLD.
 */
export function thresholdsFor(cfg) {
  const T = cfg.thresholds
  const stop = isProductionRun(cfg)
  const errors = (expr) => (stop ? [{ threshold: expr, abortOnFail: true, delayAbortEval: ABORT_DELAY }] : [expr])
  const th = {
    http_req_failed: errors(`rate<${T.ERROR_RATE_MAX}`),
    'http_req_duration{kind:api}': [`p(95)<${T.P95_MS}`, `p(99)<${T.P99_MS}`],
    'http_req_duration{kind:auth}': [`p(95)<${T.AUTH_P95_MS}`],
    ws_errors: errors(`rate<${T.ERROR_RATE_MAX}`),
    ws_join_ms: [`p(95)<${T.WS_JOIN_P95_MS}`],
    ws_ack_ms: [`p(95)<${T.WS_ACK_P95_MS}`],
    session_failed: errors(`rate<${T.ERROR_RATE_MAX}`),
    checks: [`rate>${T.CHECKS_MIN}`],
  }
  if (cfg.browserVUs > 0) {
    Object.assign(th, {
      browser_web_vital_lcp: [`p(95)<${T.LCP_P95_MS}`],
      browser_web_vital_fcp: [`p(95)<${T.FCP_P95_MS}`],
      browser_web_vital_inp: [`p(95)<${T.INP_P95_MS}`],
      browser_ui_errors: [`rate<${T.UI_ERROR_RATE_MAX}`],
      collab_visible_ms: [`p(95)<${T.COLLAB_P95_MS}`],
    })
    // With mocks on, the page must not reach any origin but the target.
    if (cfg.mockExternal) th.browser_external_requests = ['count<1']
  }
  return th
}

const avg = ([a, b]) => (a + b) / 2

/**
 * Expected traffic per concurrent VU of each persona, from BEHAVIOUR and the
 * session length: HTTP requests per minute and sync UPDATE frames per minute.
 * An estimate for sizing (README tables); the run measures the real values.
 */
export function estimate(cfg) {
  const B = BEHAVIOUR
  const s = cfg.thinkScale
  const think = avg(B.think) * s
  const sessionMin = cfg.sessionS / 60
  const sign = 4 // register or login, me, list, logout
  const keystroke = 60 / cfg.typingCPM
  const burst = avg(B.burstChars)
  const burstS = burst * keystroke
  // One UPDATE per COALESCE_MS window, not per key (#181): the keys of a
  // burst go out in about burst / keysPerWindow frames, at least one.
  const burstUpdates = Math.max(1, burst / keysPerWindow(keystroke * 1000, cfg.coalesceMs))

  // reader: per visit GET document + socket, dwell, back to the list.
  const visitS = avg(B.readDwell) * s + think
  const visits = cfg.sessionS / visitS
  const reader = { http: (sign + visits * 2) / sessionMin, updates: 0, joins: visits / sessionMin }

  // editor: one document per session, typing bursts and pauses.
  const editCycleS = burstS + avg(B.editPause) * s
  const editor = { http: (sign + 1.5) / sessionMin, updates: (60 / editCycleS) * burstUpdates, joins: 1 / sessionMin }

  // power: a search, sometimes a result (3 requests) or the trash.
  const pThink = avg(B.powerThink) * s
  const powerCycleS = pThink * (1 + B.powerOpen)
  const powerReqs = 1 + B.powerOpen * 3 + B.powerTrash
  const power = { http: (60 / powerCycleS) * powerReqs, updates: 0, joins: 0 }

  // heavy: a typing burst, then version save/list/get/restore, link and
  // member sharing (5 requests), duplicate and delete the copy (3), with a
  // think between the four groups. The restore is one UPDATE.
  const heavyCycleS = burstS + 4 * think
  const heavy = { http: (60 / heavyCycleS) * 11, updates: (60 / heavyCycleS) * (burstUpdates + 1), joins: 1 / sessionMin }

  const per = { reader, editor, power, heavy }
  let httpPerS = 0
  let updatesPerS = 0
  let joinsPerS = 0
  for (const p of PERSONAS) {
    const vus = cfg.personas[p].vus
    httpPerS += (vus * per[p].http) / 60
    updatesPerS += (vus * per[p].updates) / 60
    joinsPerS += (vus * per[p].joins) / 60
  }
  return { per, httpPerS, updatesPerS, joinsPerS }
}
