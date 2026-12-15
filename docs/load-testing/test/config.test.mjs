// Unit tests of k6/config.js: Little's Law, parameters and the safety switch.
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

import * as config from '../k6/config.js'
import { TIERS, TIER_NAMES, estimate, isLocalURL, loadConfig, parseWeights, seconds } from '../k6/config.js'

const confirmed = { CONFIRM_COST: 'yes' }

test('durations', () => {
  assert.equal(seconds('90s'), 90)
  assert.equal(seconds('10m'), 600)
  assert.equal(seconds('1h30m'), 5400)
  assert.equal(seconds('45'), 45)
  assert.throws(() => seconds('10 minutes'), /not a duration/)
  assert.throws(() => seconds('10mx'), /not a duration/)
})

test('the seven tiers and Little\'s Law', () => {
  assert.deepEqual(TIER_NAMES, ['smoke', '1k', '5k', '10k', '25k', '50k', '75k', '100k'])
  for (const name of TIER_NAMES.slice(1)) {
    const cfg = loadConfig({ TIER: name, ...confirmed })
    // λ = users / 60 min, W = 10 min: L = users / 6.
    assert.equal(cfg.users, TIERS[name].users)
    assert.ok(Math.abs(cfg.arrivalPerMin - cfg.users / 60) < 1e-9)
    assert.ok(Math.abs(cfg.concurrent - cfg.users / 6) < 1e-9)
    const vus = Object.values(cfg.personas).reduce((a, p) => a + p.vus, 0)
    assert.ok(Math.abs(vus - cfg.concurrent) < 1e-6)
  }
  const smoke = loadConfig({ TIER: 'smoke' })
  assert.equal(Math.round(smoke.concurrent), 20)
})

test('persona weights are configurable and normalised', () => {
  assert.deepEqual(parseWeights(''), { reader: 0.6, editor: 0.25, power: 0.1, heavy: 0.05 })
  assert.deepEqual(parseWeights('reader=1,editor=1'), { reader: 0.5, editor: 0.5, power: 0, heavy: 0 })
  assert.throws(() => parseWeights('lurker=5'), /unknown persona/)
  assert.throws(() => parseWeights('reader=0'), /at least one/)
  // Twice the editors: more sync UPDATEs than the 1K plan (#200).
  assert.throws(() => loadConfig({ TIER: '1k', PERSONAS: 'reader=50,editor=50' }), /sync UPDATE/)
  const cfg = loadConfig({ TIER: '1k', PERSONAS: 'reader=50,editor=50', ...confirmed })
  assert.equal(cfg.personas.power.perHour, 0)
  assert.equal(cfg.personas.reader.perHour, 500)
})

test('every parameter can be overridden', () => {
  const cfg = loadConfig({
    TIER: '1k', USERS: '600', SESSION: '5m', PEAK_WINDOW: '30m', RAMP_UP: '2m', HOLD: '3m',
    BROWSER_VUS: '0', BASE_URL: 'http://app:8080/', LOCAL_HOSTS: 'app', P95_MS: '250', SEED_DOCS: '4',
  })
  assert.equal(cfg.baseURL, 'http://app:8080')
  assert.equal(cfg.wsURL, 'ws://app:8080')
  assert.equal(cfg.concurrent, 100)
  assert.equal(cfg.rampUpS, 120)
  assert.equal(cfg.holdS, 180)
  assert.equal(cfg.browserVUs, 0)
  assert.equal(cfg.thresholds.P95_MS, 250)
  assert.equal(cfg.seedDocs, 4)
  const rate = loadConfig({ TIER: 'smoke', ARRIVAL_RATE: '30', SESSION: '1m' })
  assert.equal(rate.concurrent, 30)
  assert.throws(() => loadConfig({ TIER: '2k' }), /TIER must be one of/)
  const browsersOnly = loadConfig({ TIER: '1k', SCENARIOS: 'browser' })
  assert.equal(browsersOnly.browserVUs, 2)
  assert.ok(Object.values(browsersOnly.personas).every((p) => p.perHour === 0 && p.vus === 0))
  const protocolOnly = loadConfig({ TIER: '1k', SCENARIOS: 'protocol' })
  assert.equal(protocolOnly.browserVUs, 0)
  assert.equal(protocolOnly.personas.reader.perHour, 600)
  assert.throws(() => loadConfig({ TIER: '1k', SCENARIOS: 'api' }), /SCENARIOS/)
  assert.throws(() => loadConfig({ TIER: 'smoke', USERS: '-1' }), /USERS/)
})

test('above the 1K tier needs CONFIRM_COST=yes', () => {
  assert.doesNotThrow(() => loadConfig({ TIER: '1k' }))
  for (const name of ['5k', '10k', '25k', '50k', '75k', '100k']) {
    assert.throws(() => loadConfig({ TIER: name }), /CONFIRM_COST=yes/)
    assert.throws(() => loadConfig({ TIER: name, CONFIRM_COST: 'true' }), /CONFIRM_COST=yes/)
    assert.doesNotThrow(() => loadConfig({ TIER: name, ...confirmed }))
  }
  // Overrides that push a small tier past 1k count too.
  assert.throws(() => loadConfig({ TIER: '1k', USERS: '1001' }), /CONFIRM_COST/)
  assert.throws(() => loadConfig({ TIER: 'smoke', ARRIVAL_RATE: '1000' }), /concurrent sessions/)
  assert.throws(() => loadConfig({ TIER: '1k', BROWSER_VUS: '3' }), /browsers/)
})

test('a production URL needs ALLOW_PROD=yes', () => {
  for (const url of ['http://localhost:8080', 'http://127.0.0.1:8080', 'http://127.1.2.3', 'http://[::1]:8080',
    'http://web.localhost', 'http://LOCALHOST:8080']) {
    assert.ok(isLocalURL(url), url)
    assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', BASE_URL: url }))
  }
  for (const url of ['https://collab.kz', 'https://app.example.com', 'http://k8s-collab-123.eu-central-1.elb.amazonaws.com',
    'http://10.0.1.20:8080', 'http://3.120.1.1', 'http://localhost.evil.com', 'http://0.0.0.0:8080']) {
    assert.ok(!isLocalURL(url), url)
    assert.throws(() => loadConfig({ TIER: 'smoke', BASE_URL: url }), /ALLOW_PROD=yes/)
  }
  assert.throws(() => loadConfig({ TIER: 'smoke', BASE_URL: 'localhost:8080' }), /BASE_URL must look like/)
})

// #199: single-label names (the production Service is "collab-editor"),
// decimal-integer IPv4 and private ranges are not local by themselves.
test('only loopback and LOCAL_HOSTS count as local (#199)', () => {
  for (const url of ['http://collab-editor', 'http://collab-editor:80', 'http://app:8080', 'http://3627733508',
    'http://2130706433:8080', 'http://host.docker.internal:8080', 'http://172.18.0.2:8080', 'http://192.168.1.5']) {
    assert.ok(!isLocalURL(url), url)
    assert.throws(() => loadConfig({ TIER: 'smoke', BASE_URL: url }), /ALLOW_PROD=yes/, url)
  }
  // An explicit list of local names: compose services, Docker Desktop's host.
  const env = { TIER: 'smoke', LOCAL_HOSTS: 'app, host.docker.internal' }
  assert.doesNotThrow(() => loadConfig({ ...env, BASE_URL: 'http://app:8080' }))
  assert.doesNotThrow(() => loadConfig({ ...env, BASE_URL: 'http://host.docker.internal:8080' }))
  assert.throws(() => loadConfig({ ...env, BASE_URL: 'http://collab-editor' }), /ALLOW_PROD=yes/)
  assert.throws(() => loadConfig({ ...env, LOCAL_HOSTS: 'app,10.0.0.0/8' }), /LOCAL_HOSTS/)
})

// #199: a port-forward or tunnel to production lands on localhost, so the
// URL alone cannot tell. Before any write, setup() sends POST /api/logout
// (no session, nothing stored) and checks the cleared session cookie: only
// APP_ENV=development leaves out its Secure attribute.
test('the target itself must say development, or ALLOW_PROD=yes (#199)', () => {
  assert.equal(typeof config.checkTarget, 'function', 'config.checkTarget')
  const dev = ['session=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax']
  const prod = ['session=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Lax']
  assert.equal(config.checkTarget({}, dev), 'development')
  assert.throws(() => config.checkTarget({}, prod), /ALLOW_PROD=yes/)
  assert.throws(() => config.checkTarget({}, ['session=; Path=/; secure']), /ALLOW_PROD=yes/)
  assert.equal(config.checkTarget({ ALLOW_PROD: 'yes' }, prod), 'production')
  // #294: a Secure server names it __Host-session; still refused, and for
  // being Secure, not for setting no session cookie.
  const hostProd = ['__Host-session=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Lax']
  assert.throws(() => config.checkTarget({}, hostProd), /its session cookie is Secure/)
  assert.equal(config.checkTarget({ ALLOW_PROD: 'yes' }, hostProd), 'production')
  // Not the collab-editor (no session cookie at all): refused unless allowed.
  assert.throws(() => config.checkTarget({}, []), /cannot confirm/)
  assert.throws(() => config.checkTarget({}, ['other=1; Path=/']), /cannot confirm/)
  assert.equal(config.checkTarget({ ALLOW_PROD: 'yes' }, []), 'production')
})

test('traffic estimate grows with the tier', () => {
  const small = estimate(loadConfig({ TIER: '1k' }))
  const big = estimate(loadConfig({ TIER: '100k', ...confirmed }))
  assert.ok(small.httpPerS > 0 && small.updatesPerS > 0)
  assert.ok(Math.abs(big.httpPerS / small.httpPerS - 100) < 1e-6)
})

// #200: the knobs that set the request rate and the duration count too.
test('THINK_SCALE, TYPING_CPM and HOLD above the 1K plan need CONFIRM_COST=yes (#200)', () => {
  assert.throws(() => loadConfig({ TIER: '1k', THINK_SCALE: '0' }), /THINK_SCALE/)
  assert.throws(() => loadConfig({ TIER: 'smoke', THINK_SCALE: '0.01', CONFIRM_COST: 'yes' }), /THINK_SCALE/)
  for (const over of [{ THINK_SCALE: '0.3' }, { TYPING_CPM: '600000' }, { HOLD: '48h' }, { RAMP_UP: '2h' }]) {
    assert.throws(() => loadConfig({ TIER: '1k', ...over }), /CONFIRM_COST=yes/, JSON.stringify(over))
    assert.doesNotThrow(() => loadConfig({ TIER: '1k', ...over, ...confirmed }), JSON.stringify(over))
  }
  // The README's quick check stays free on the smoke tier.
  assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', THINK_SCALE: '0.3' }))
  assert.doesNotThrow(() => loadConfig({ TIER: '1k', THINK_SCALE: '2', HOLD: '5m' }))
})

test('a production run stops itself when errors cross the threshold (#200)', () => {
  assert.equal(typeof config.thresholdsFor, 'function', 'config.thresholdsFor')
  const prod = config.thresholdsFor(loadConfig({ TIER: 'smoke', BASE_URL: 'https://collab.example.com', ALLOW_PROD: 'yes',
    RUN_ID: '0a1b2c3d4e5f', LOADTEST_PASSWORD: 'a-long-random-password-for-this-run' }))
  for (const name of ['http_req_failed', 'ws_errors', 'session_failed']) {
    const [t] = prod[name]
    assert.equal(t.abortOnFail, true, name)
    assert.match(t.delayAbortEval, /^\d+[sm]$/, name)
    assert.match(t.threshold, /^rate</, name)
  }
  // A local run keeps going, so the whole picture of a saturated stack is recorded.
  const local = config.thresholdsFor(loadConfig({ TIER: 'smoke' }))
  assert.deepEqual(local.http_req_failed, ['rate<0.01'])
  assert.deepEqual(local['http_req_duration{kind:api}'], ['p(95)<500', 'p(99)<1500'])
})

// #197: production accounts must not use the password in this repository,
// and every production run needs a RUN_ID that cleanup.sql can delete.
const prodEnv = { TIER: 'smoke', BASE_URL: 'https://collab.example.com', ALLOW_PROD: 'yes' }
const strong = 'k3J9-vQ2x-Lm8r-Zt4w-Hy6p'

test('a production run needs its own password and RUN_ID (#197)', () => {
  assert.throws(() => loadConfig({ ...prodEnv, RUN_ID: 'r1' }), /LOADTEST_PASSWORD/)
  assert.throws(() => loadConfig({ ...prodEnv, RUN_ID: 'r1', LOADTEST_PASSWORD: 'load-test-password-1' }), /LOADTEST_PASSWORD/)
  assert.throws(() => loadConfig({ ...prodEnv, RUN_ID: 'r1', LOADTEST_PASSWORD: 'short-pass' }), /LOADTEST_PASSWORD/)
  assert.throws(() => loadConfig({ ...prodEnv, LOADTEST_PASSWORD: strong }), /RUN_ID/)
  // ALLOW_PROD=yes on a local URL (a port-forward) is a production run too.
  assert.throws(() => loadConfig({ TIER: 'smoke', ALLOW_PROD: 'yes', RUN_ID: 'r1' }), /LOADTEST_PASSWORD/)
  const cfg = loadConfig({ ...prodEnv, RUN_ID: '0a1b2c3d4e5f', LOADTEST_PASSWORD: strong })
  assert.equal(cfg.password, strong)
  // Local runs keep the documented default.
  assert.equal(loadConfig({ TIER: 'smoke' }).password, 'load-test-password-1')
})

test('run.sh passes the password to docker by name, not by value (#197)', () => {
  const dir = mkdtempSync(join(tmpdir(), 'lt-run-'))
  const argsFile = join(dir, 'args')
  writeFileSync(join(dir, 'docker'), `#!/bin/sh\nprintf '%s\\n' "$@" > "${argsFile}"\nprintf 'env=%s\\n' "$LOADTEST_PASSWORD" >> "${argsFile}"\n`, { mode: 0o755 })
  const run = spawnSync('bash', [fileURLToPath(new URL('../run.sh', import.meta.url)), 'smoke', 'http://localhost:8080'], {
    env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, K6_RUNNER: 'docker', RESULTS_DIR: join(dir, 'results'), LOADTEST_PASSWORD: strong },
    encoding: 'utf8',
  })
  assert.equal(run.status, 0, run.stderr)
  const args = readFileSync(argsFile, 'utf8').split('\n')
  assert.ok(args.includes('LOADTEST_PASSWORD'), args.join(' '))
  assert.ok(!args.some((a) => a !== `env=${strong}` && a.includes(strong)), 'password on the docker command line')
  assert.ok(args.includes(`env=${strong}`), 'docker gets it from its environment')
})

// #198: production must not be loaded around its rate limits by trusting
// generator addresses, so a production run never sends X-Forwarded-For.
test('a production run sends no X-Forwarded-For (#198)', () => {
  const prod = { ...prodEnv, RUN_ID: '0a1b2c3d4e5f', LOADTEST_PASSWORD: strong }
  assert.equal(loadConfig(prod).spoofClientIP, false)
  assert.equal(loadConfig({ ...prod, CLIENT_IP_SPOOF: '1' }).spoofClientIP, false)
  assert.equal(loadConfig({ TIER: 'smoke', ALLOW_PROD: 'yes', RUN_ID: '0a1b2c3d4e5f', LOADTEST_PASSWORD: strong }).spoofClientIP, false)
  assert.equal(loadConfig({ TIER: 'smoke' }).spoofClientIP, true)
  assert.equal(loadConfig({ TIER: 'smoke', CLIENT_IP_SPOOF: '0' }).spoofClientIP, false)
})

test('a refused run exits 107 through run.sh and plan.mjs, as k6 does', () => {
  const plan = fileURLToPath(new URL('../plan.mjs', import.meta.url))
  const refused = spawnSync(process.execPath, [plan, '--run'], { env: { ...process.env, TIER: '5k', CONFIRM_COST: '' }, encoding: 'utf8' })
  assert.equal(refused.status, 107, refused.stderr)
  assert.match(refused.stderr, /CONFIRM_COST=yes/)
  const bad = spawnSync('bash', [fileURLToPath(new URL('../run.sh', import.meta.url)), 'smoke', 'https://collab.example.com'],
    { env: { ...process.env, ALLOW_PROD: '', RESULTS_DIR: mkdtempSync(join(tmpdir(), 'lt-run-')) }, encoding: 'utf8' })
  assert.equal(bad.status, 107, bad.stderr)
})

// #202: INP is measured and thresholded; metered external APIs are mocked
// unless the run is confirmed as paid.
test('INP threshold and the MOCK_EXTERNAL switch (#202)', () => {
  const th = config.thresholdsFor(loadConfig({ TIER: 'smoke' }))
  assert.deepEqual(th.browser_web_vital_inp, ['p(95)<200'])
  assert.deepEqual(th.browser_external_requests, ['count<1'])
  assert.deepEqual(config.thresholdsFor(loadConfig({ TIER: 'smoke', INP_P95_MS: '350' })).browser_web_vital_inp, ['p(95)<350'])
  assert.equal(config.thresholdsFor(loadConfig({ TIER: 'smoke', BROWSER_VUS: '0' })).browser_web_vital_inp, undefined)
  assert.equal(loadConfig({ TIER: 'smoke' }).mockExternal, true)
  assert.throws(() => loadConfig({ TIER: 'smoke', MOCK_EXTERNAL: '0' }), /MOCK_EXTERNAL=0.*CONFIRM_COST=yes|CONFIRM_COST=yes/)
  const live = loadConfig({ TIER: 'smoke', MOCK_EXTERNAL: '0', ...confirmed })
  assert.equal(live.mockExternal, false)
  assert.equal(config.thresholdsFor(live).browser_external_requests, undefined)
  assert.throws(() => loadConfig({ TIER: 'smoke', MOCK_EXTERNAL: 'yes' }), /MOCK_EXTERNAL/)
})

// #211: cleanup.sql picks a run's accounts by name, so a production run's
// RUN_ID must be long and random: exactly 12 hex characters (openssl rand -hex 6).
test('a production run needs a RUN_ID of 12 hex characters (#211)', () => {
  const prod = { ...prodEnv, LOADTEST_PASSWORD: strong }
  for (const id of ['a', 'r1', 'abc123', 'ltt1', '0a1b2c3d4e5', '0a1b2c3d4e5g', 'zzzzzzzzzzzz']) {
    assert.throws(() => loadConfig({ ...prod, RUN_ID: id }), /RUN_ID/, id)
  }
  assert.equal(loadConfig({ ...prod, RUN_ID: '0a1b2c3d4e5f' }).runID, '0a1b2c3d4e5f')
  // Local runs keep short readable ids.
  assert.equal(loadConfig({ TIER: 'smoke', RUN_ID: 'qa1' }).runID, 'qa1')
})

// #210: thresholds hold the production auto-abort, so a production run
// cannot turn them off (k6 flags and variables the script cannot see).
test('a production run keeps its thresholds (#210)', () => {
  const prod = { ...prodEnv, LOADTEST_PASSWORD: strong, RUN_ID: '0a1b2c3d4e5f' }
  assert.doesNotThrow(() => loadConfig(prod))
  for (const off of [{ K6_NO_THRESHOLDS: 'true' }, { K6_NO_THRESHOLDS: '1' }, { K6_ARGS: '--no-thresholds' },
    { K6_ARGS: '--out json=x --no-thresholds=true' }, { K6_ARGS: '--config k6.json' }, { K6_ARGS: '-c k6.json' }, { K6_CONFIG: 'k6.json' }]) {
    assert.throws(() => loadConfig({ ...prod, ...off }), /threshold/, JSON.stringify(off))
    assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', ...off }), JSON.stringify(off))
  }
  assert.doesNotThrow(() => loadConfig({ ...prod, K6_NO_THRESHOLDS: 'false', K6_ARGS: '--verbose' }))
})

// #212: the seed volume (accounts, documents and their UPDATEs, written in
// setup) counts toward the 1K bar too.
test('SEED_DOCS and SEED_PARAGRAPHS above the 1K plan need CONFIRM_COST=yes (#212)', () => {
  for (const over of [{ SEED_DOCS: '100000' }, { SEED_DOCS: '6' }, { SEED_PARAGRAPHS: '100000' }, { SEED_PARAGRAPHS: '13' }]) {
    assert.throws(() => loadConfig({ TIER: '1k', ...over }), /CONFIRM_COST=yes/, JSON.stringify(over))
    assert.doesNotThrow(() => loadConfig({ TIER: '1k', ...over, ...confirmed }), JSON.stringify(over))
  }
  assert.doesNotThrow(() => loadConfig({ TIER: '1k', SEED_DOCS: '5', SEED_PARAGRAPHS: '12' }))
  assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', SEED_DOCS: '1', SEED_PARAGRAPHS: '0' }))
})
