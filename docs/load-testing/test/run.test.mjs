// Unit tests of run.sh: what it hands to k6 (through a stub docker).
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

// A made-up value of production length, the same as config.test.mjs's.
const strong = 'k3J9-vQ2x-Lm8r-Zt4w-Hy6p'
const runSh = fileURLToPath(new URL('../run.sh', import.meta.url))
const workflow = fileURLToPath(new URL('../../../.github/workflows/loadtest.yml', import.meta.url))

/** Runs run.sh with a stub docker that records its arguments; returns the result and those arguments (null if docker never ran). */
function runWithStub(env, tier = 'smoke') {
  const dir = mkdtempSync(join(tmpdir(), 'lt-run-'))
  const argsFile = join(dir, 'args')
  writeFileSync(join(dir, 'docker'), `#!/bin/sh\nprintf '%s\\n' "$@" > "${argsFile}"\n`, { mode: 0o755 })
  const clean = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith('K6_') && k !== 'SHARD'))
  const run = spawnSync('bash', [runSh, tier, 'http://localhost:8080'], {
    env: { ...clean, PATH: `${dir}:${process.env.PATH}`, K6_RUNNER: 'docker', RESULTS_DIR: join(dir, 'results'), ...env },
    encoding: 'utf8',
  })
  return { run, args: existsSync(argsFile) ? readFileSync(argsFile, 'utf8').split('\n') : null }
}

const flag = (args, name) => {
  const i = args.indexOf(name)
  return i < 0 ? null : args[i + 1]
}

// #202 (QA): k6 ignores K6_EXECUTION_SEGMENT in the environment, so every
// shard ran the whole tier. A shard is k6's command-line flags.
test('SHARD=i/n becomes k6 execution-segment flags (#202)', () => {
  const { run, args } = runWithStub({ SHARD: '2/4' })
  assert.equal(run.status, 0, run.stderr)
  assert.equal(flag(args, '--execution-segment'), '1/4:2/4')
  assert.equal(flag(args, '--execution-segment-sequence'), '0,1/4,2/4,3/4,1')
  const one = runWithStub({ SHARD: '1/1' })
  assert.equal(one.run.status, 0, one.run.stderr)
  assert.equal(flag(one.args, '--execution-segment'), null)
})

test('a bad SHARD and the ignored K6_EXECUTION_SEGMENT variables are refused (#202)', () => {
  for (const env of [{ SHARD: '0/2' }, { SHARD: '3/2' }, { SHARD: '1' }, { SHARD: '1/2;x' },
    { K6_EXECUTION_SEGMENT: '0:1/2' }, { K6_EXECUTION_SEGMENT_SEQUENCE: '0,1/2,1' }]) {
    const { run, args } = runWithStub(env)
    assert.equal(run.status, 107, `${JSON.stringify(env)}: ${run.stderr}`)
    assert.equal(args, null, `${JSON.stringify(env)}: k6 started`)
  }
})

test('the workflow gives each shard to run.sh as SHARD (#202)', () => {
  const yml = readFileSync(workflow, 'utf8')
  assert.ok(!/K6_EXECUTION_SEGMENT/.test(yml), 'loadtest.yml still sets K6_EXECUTION_SEGMENT')
  assert.match(yml, /SHARD="\$SHARD_INDEX\/\$SHARD_COUNT"/)
})

// #210: --no-thresholds turned off the production auto-abort of #200, and
// the failing run exited 0. A production run refuses it; k6 sees K6_ARGS too.
test('a production run refuses --no-thresholds before k6 starts (#210)', () => {
  const prod = { ALLOW_PROD: 'yes', RUN_ID: '0a1b2c3d4e5f', LOADTEST_PASSWORD: strong }
  for (const env of [{ K6_ARGS: '--no-thresholds' }, { K6_ARGS: '--verbose --no-thresholds=true' }, { K6_NO_THRESHOLDS: 'true' }]) {
    const { run, args } = runWithStub({ ...prod, ...env })
    assert.equal(run.status, 107, `${JSON.stringify(env)}: ${run.stderr}`)
    assert.equal(args, null, `${JSON.stringify(env)}: k6 started`)
  }
  // A local run may still turn thresholds off; the extra flags reach k6's own check too.
  const local = runWithStub({ K6_ARGS: '--no-thresholds' })
  assert.equal(local.run.status, 0, local.run.stderr)
  assert.ok(local.args.includes('--no-thresholds'))
  assert.ok(local.args.includes('K6_ARGS'), 'K6_ARGS is passed to the container by name')
})
