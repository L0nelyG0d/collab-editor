// Unit tests of tools/report.mjs against the committed 5k run.
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

import { loadRun, parseCSV, row, tiers, timeline } from '../tools/report.mjs'
import { loadConfig } from '../k6/config.js'

const dir = fileURLToPath(new URL('../results/local-5k', import.meta.url))

test('CSV samples', () => {
  assert.deepEqual(parseCSV('t,a,b\n5,1.5,\n10,2,3\n'), [{ t: 5, a: 1.5, b: null }, { t: 10, a: 2, b: 3 }])
})

test('a REPORT row from a run', () => {
  const run = loadRun(dir)
  assert.equal(run.plan.tier, '5k')
  const cells = row([run]).split('|').map((c) => c.trim())
  assert.equal(cells[1], '5k')
  assert.equal(cells[2], '5,000')
  assert.match(cells[3], /^5 \+ \d[\d,]* \(plan 833\)$/)
  assert.match(cells[10], /^0\.00 % \/ 0\.00 %$/)
  // Shards add up: the same run twice counts twice the VUs and requests.
  const two = row([run, run]).split('|').map((c) => c.trim())
  assert.equal(two[1], '5k (2 shards)')
})

test('SVG graphs', () => {
  const run = loadRun(dir)
  for (const svg of [timeline(run), tiers([run, run], 'x')]) {
    assert.match(svg, /^<svg xmlns="http:\/\/www.w3.org\/2000\/svg"/)
    assert.ok(!svg.includes('NaN'), 'no NaN coordinates')
  }
})

test('SEED_DOCS_PER_OWNER stays within the documents limit', () => {
  assert.equal(loadConfig({ TIER: 'smoke' }).seedDocsPerOwner, 50)
  assert.equal(loadConfig({ TIER: 'smoke', SEED_DOCS_PER_OWNER: '1' }).seedDocsPerOwner, 1)
  assert.throws(() => loadConfig({ TIER: 'smoke', SEED_DOCS_PER_OWNER: '101' }), /at most 100/)
})
