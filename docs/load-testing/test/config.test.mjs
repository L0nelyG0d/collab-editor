// Unit tests of k6/config.js: Little's Law, parameters and the safety switch.
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { test } from 'node:test'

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
  const cfg = loadConfig({ TIER: '1k', PERSONAS: 'reader=50,editor=50' })
  assert.equal(cfg.personas.power.perHour, 0)
  assert.equal(cfg.personas.reader.perHour, 500)
})

test('every parameter can be overridden', () => {
  const cfg = loadConfig({
    TIER: '1k', USERS: '600', SESSION: '5m', PEAK_WINDOW: '30m', RAMP_UP: '2m', HOLD: '3m',
    BROWSER_VUS: '0', BASE_URL: 'http://app:8080/', P95_MS: '250', SEED_DOCS: '7',
  })
  assert.equal(cfg.baseURL, 'http://app:8080')
  assert.equal(cfg.wsURL, 'ws://app:8080')
  assert.equal(cfg.concurrent, 100)
  assert.equal(cfg.rampUpS, 120)
  assert.equal(cfg.holdS, 180)
  assert.equal(cfg.browserVUs, 0)
  assert.equal(cfg.thresholds.P95_MS, 250)
  assert.equal(cfg.seedDocs, 7)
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
  for (const url of ['http://localhost:8080', 'http://127.0.0.1:8080', 'http://app:8080', 'http://[::1]:8080',
    'http://host.docker.internal:8080', 'http://172.18.0.2:8080', 'http://192.168.1.5', 'http://web.localhost']) {
    assert.ok(isLocalURL(url), url)
    assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', BASE_URL: url }))
  }
  for (const url of ['https://collab.kz', 'https://app.example.com', 'http://k8s-collab-123.eu-central-1.elb.amazonaws.com',
    'http://10.0.1.20:8080', 'http://3.120.1.1', 'http://localhost.evil.com']) {
    assert.ok(!isLocalURL(url), url)
    assert.throws(() => loadConfig({ TIER: 'smoke', BASE_URL: url }), /ALLOW_PROD=yes/)
    assert.doesNotThrow(() => loadConfig({ TIER: 'smoke', BASE_URL: url, ALLOW_PROD: 'yes' }))
  }
  assert.throws(() => loadConfig({ TIER: 'smoke', BASE_URL: 'localhost:8080' }), /BASE_URL must look like/)
})

test('traffic estimate grows with the tier', () => {
  const small = estimate(loadConfig({ TIER: '1k' }))
  const big = estimate(loadConfig({ TIER: '100k', ...confirmed }))
  assert.ok(small.httpPerS > 0 && small.updatesPerS > 0)
  assert.ok(Math.abs(big.httpPerS / small.httpPerS - 100) < 1e-6)
})
