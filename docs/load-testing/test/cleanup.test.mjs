// Tests of cleanup.sql against PostgreSQL, in a schema of their own with the
// app's schema (backend/db/schema.sql). They need psql and TEST_DATABASE_URL
// (CI's backend job has both) and are skipped without them.
//   TEST_DATABASE_URL=postgres://... node --test docs/load-testing/test/cleanup.test.mjs
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'

const db = process.env.TEST_DATABASE_URL
const hasPsql = spawnSync('psql', ['--version']).status === 0
const skip = !db || !hasPsql ? 'needs psql and TEST_DATABASE_URL' : false
const cleanup = fileURLToPath(new URL('../cleanup.sql', import.meta.url))
const schemaSQL = fileURLToPath(new URL('../../../backend/db/schema.sql', import.meta.url))
const schema = `lt_cleanup_${process.pid}`
const run = '0a1b2c3d4e5f' // the README's `openssl rand -hex 6`

/** psql in the test's schema. */
function psql(args, input) {
  return spawnSync('psql', ['-X', '-q', '-v', 'ON_ERROR_STOP=1', db, ...args], {
    env: { ...process.env, PGOPTIONS: `-c search_path=${schema},public` },
    input,
    encoding: 'utf8',
  })
}
const query = (sql) => {
  const r = psql(['-tA', '-c', sql])
  assert.equal(r.status, 0, r.stderr)
  return r.stdout.trim()
}
const usernames = () => query('SELECT string_agg(username, \',\' ORDER BY username) FROM users').split(',')

before(() => {
  if (skip) return
  const r = psql(['-c', `CREATE SCHEMA ${schema}`])
  assert.equal(r.status, 0, r.stderr)
  const s = psql(['-f', schemaSQL])
  assert.equal(s.status, 0, s.stderr)
  // The run's accounts with a document, and real users whose names look like
  // a run's: one a 1-character RUN_ID would match, one a 3-character one.
  query(`INSERT INTO users (username, password_hash) VALUES
    ('lt${run}u0', 'x'), ('lt${run}s0', 'x'), ('lt${run}b1', 'x'), ('ltau7', 'x'), ('ltabcu1', 'x'), ('realuser', 'x')`)
  query(`INSERT INTO documents (owner_id, title) SELECT id, username || ' doc' FROM users`)
})

after(() => {
  if (!skip) psql(['-c', `DROP SCHEMA IF EXISTS ${schema} CASCADE`])
})

// #211: a short RUN_ID matched real accounts, and a refusal exited 0.
test('cleanup.sql refuses a weak RUN_ID with a non-zero exit (#211)', { skip }, () => {
  for (const args of [[], ['-v', 'run_id=a'], ['-v', 'run_id=abc'], ['-v', 'run_id=0A1B2C3D4E5F'], ['-v', 'run_id=0a1b2c3d4e5'],
    ['-v', 'run_id=0a1b2c3d4e5fa'], ['-v', 'run_id=0a1b2c3d4e5g'], ['-v', "run_id=a' OR '1'='1"]]) {
    const r = psql([...args, '-v', 'commit=yes', '-f', cleanup])
    assert.notEqual(r.status, 0, `${args.join(' ')}: exit 0\n${r.stdout}`)
    assert.match(r.stdout + r.stderr, /cleanup\.sql: run_id must be/, args.join(' '))
  }
  assert.ok(usernames().includes('ltau7'), 'ltau7 deleted')
  assert.ok(usernames().includes('ltabcu1'), 'ltabcu1 deleted')
})

test('cleanup.sql deletes exactly the run, after a dry run (#211)', { skip }, () => {
  const dry = psql(['-v', `run_id=${run}`, '-f', cleanup])
  assert.equal(dry.status, 0, dry.stderr)
  assert.match(dry.stdout, /dry run, nothing deleted/)
  assert.equal(usernames().length, 6)
  const del = psql(['-v', `run_id=${run}`, '-v', 'commit=yes', '-f', cleanup])
  assert.equal(del.status, 0, del.stderr)
  assert.match(del.stdout, /cleanup\.sql: deleted/)
  assert.deepEqual(usernames(), ['ltabcu1', 'ltau7', 'realuser'])
  assert.equal(query('SELECT count(*) FROM documents'), '3')
})
