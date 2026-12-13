// Unit tests of tools/report.mjs against the committed 5k run.
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

import * as report from '../tools/report.mjs'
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

// #202 (QA): shards split the browsers too, so the shards of one tier add up
// to the tier's browsers, not to one full set per shard.
test('a sharded row counts the tier\'s browsers once (#202)', () => {
  const run = loadRun(dir)
  const vusMax = run.summary.metrics.vus.values.max
  const shard = (seg) => ({ ...run, plan: { ...run.plan, executionSegment: seg } })
  const cells = row([shard('0:1/2'), shard('1/2:1')]).split('|').map((c) => c.trim())
  assert.equal(cells[1], '5k (2 shards)')
  assert.equal(cells[3], `5 + ${(2 * vusMax - 5).toLocaleString('en-US')} (plan 833)`)
  // One shard alone: its share of the browsers, as k6 splits them.
  const half = row([shard('0:1/2')]).split('|').map((c) => c.trim())
  assert.match(half[3], /^3 \+ /)
  assert.deepEqual(['0:1/4', '1/4:1/2', '1/2:3/4', '3/4:1'].map((s) => report.segmentVUs(5, s)), [2, 1, 1, 1])
  assert.equal(report.segmentVUs(50, '15/16:1'), 3)
  assert.equal(report.segmentVUs(50, ''), 50)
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

// #202: the workflow's PostgreSQL service has user "test" and database
// "collab", so psql's default database (the user's name) does not exist and
// the sampler recorded no connections. pg_stat_activity is the same from any
// database, so the sampler asks the "postgres" one, which always exists.
test('the sampler reads PostgreSQL connections with any POSTGRES_USER (#202)', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'lt-sample-'))
  // A stub docker: psql succeeds only when it names a database that exists.
  writeFileSync(join(dir, 'docker'), '#!/bin/sh\ncase " $* " in *" -d postgres "*) echo "5|2" ;; *) echo "FATAL: database \\"test\\" does not exist" >&2; exit 2 ;; esac\n', { mode: 0o755 })
  const csv = join(dir, 'samples.csv')
  const child = spawn(process.execPath, [fileURLToPath(new URL('../tools/sample.mjs', import.meta.url)), csv, '--pg-container', 'pg', '--pg-user', 'test'], {
    env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, INTERVAL: '1', K6_API: 'http://127.0.0.1:9' },
  })
  await new Promise((r) => setTimeout(r, 2500))
  child.kill('SIGTERM')
  await new Promise((r) => child.on('exit', r))
  const rows = parseCSV(readFileSync(csv, 'utf8'))
  assert.ok(rows.length > 0, 'no samples')
  assert.equal(rows[0].pg_conns, 4)
  assert.equal(rows[0].pg_active, 1)
})
