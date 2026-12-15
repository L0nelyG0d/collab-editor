// Unit tests of k6/coalesce.js: the editor persona batches its keystrokes as
// the editor does after #181 (#235). Uses the real Yjs of frontend/ to check
// the batched updates. Run from the repository root after `npm ci` in frontend/:
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { test } from 'node:test'

import { DEFAULT_COALESCE_MS, KeyCoalescer, keysPerWindow } from '../k6/coalesce.js'
import { estimate, loadConfig } from '../k6/config.js'
import { BODY_FIELD, Writer } from '../k6/yjs.js'

const require = createRequire(new URL('../../../frontend/package.json', import.meta.url))
const Y = require('yjs')

/** Timers on a hand-moved clock, so the windows are exact. */
function fakeClock() {
  let now = 0
  let next = 1
  const due = new Map() // handle -> { at, fn }
  return {
    get now() {
      return now
    },
    setTimeout(fn, ms) {
      const h = next++
      due.set(h, { at: now + ms, fn })
      return h
    },
    clearTimeout(h) {
      due.delete(h)
    },
    /** Moves the clock to t, firing every timer due on the way in order. */
    advanceTo(t) {
      for (;;) {
        let first = null
        for (const [h, d] of due) if (d.at <= t && (!first || d.at < first[1].at)) first = [h, d]
        if (!first) break
        due.delete(first[0])
        now = first[1].at
        first[1].fn()
      }
      now = t
    },
  }
}

/** Types text with the given gaps (ms) between keys; returns the sent frames. */
function typeWith(text, gaps, windowMs, newParagraph = false) {
  const clock = fakeClock()
  const writer = new Writer(4242)
  const sent = []
  const batch = new KeyCoalescer(writer, windowMs, (update, keys) => sent.push({ at: clock.now, update, keys }), clock)
  let t = 0
  for (let i = 0; i < text.length; i++) {
    clock.advanceTo(t)
    batch.key(text[i], newParagraph && i === 0)
    t += gaps(i)
  }
  clock.advanceTo(t + windowMs)
  return { sent, batch }
}

function body(updates) {
  const doc = new Y.Doc()
  for (const u of updates) {
    Y.applyUpdate(doc, u)
    assert.equal(doc.store.pendingStructs, null)
  }
  return doc
    .getXmlFragment(BODY_FIELD)
    .toArray()
    .map((p) => p.toArray().map((t) => t.toString()).join(''))
}

test('the window is the editor default of 300 ms (#181)', () => {
  const provider = readFileSync(new URL('../../../frontend/src/collab/provider.ts', import.meta.url), 'utf8')
  const m = provider.match(/const DEFAULT_COALESCE_MS = (\d+)/)
  assert.ok(m, 'DEFAULT_COALESCE_MS in frontend/src/collab/provider.ts')
  assert.equal(DEFAULT_COALESCE_MS, Number(m[1]))
  assert.equal(loadConfig({ TIER: '1k' }).coalesceMs, DEFAULT_COALESCE_MS)
})

test('keys typed in one window go out as one UPDATE, at most one per window (#235)', () => {
  const text = 'Agenda for the weekly review of the release.'
  // Every 100 ms: three keys per 300 ms window.
  const even = typeWith(text, () => 100, 300, true)
  assert.equal(even.sent.length, Math.ceil(text.length / 3))
  assert.ok(even.sent.every((s) => s.keys <= 3))

  // Gaps of 0.5 to 1.5 x 300 ms (200 CPM), as SyncSocket.type waits.
  let seed = 7
  const rnd = () => ((seed = (seed * 16807) % 2147483647) / 2147483647)
  const jitter = typeWith(text, () => 300 * (0.5 + rnd()), 300, true)
  assert.ok(jitter.sent.length < text.length, `${jitter.sent.length} UPDATEs for ${text.length} keys`)
  for (let i = 1; i < jitter.sent.length; i++) {
    assert.ok(jitter.sent[i].at - jitter.sent[i - 1].at >= 300, 'two UPDATEs inside one window')
  }

  for (const { sent } of [even, jitter]) {
    assert.equal(sent.reduce((n, s) => n + s.keys, 0), text.length)
    // The batched updates build the same paragraph as one update per key.
    assert.deepEqual(body(sent.map((s) => s.update)), [text])
  }
})

test('COALESCE_MS=0 sends one UPDATE per keystroke, as before #181', () => {
  const { sent } = typeWith('per key', () => 100, 0)
  assert.equal(sent.length, 7)
  assert.ok(sent.every((s) => s.keys === 1))
  assert.deepEqual(body(sent.map((s) => s.update)), ['per key'])
})

test('a new paragraph starts its own UPDATE; drained() waits for the last window', async () => {
  const clock = fakeClock()
  const writer = new Writer(9)
  const sent = []
  const batch = new KeyCoalescer(writer, 300, (u) => sent.push(u), clock)
  batch.key('a', true)
  batch.key('b')
  batch.key('c', true) // a paragraph inside the window: the window is cut short
  assert.equal(sent.length, 1)
  let drained = false
  const done = batch.drained().then(() => (drained = true))
  await Promise.resolve()
  assert.equal(drained, false, 'the second window is still open')
  clock.advanceTo(300)
  await done
  assert.equal(sent.length, 2)
  assert.deepEqual(body(sent), ['ab', 'c'])
  await batch.drained() // nothing open: resolves at once
})

test('keysPerWindow matches a simulation of the typing gaps', () => {
  assert.equal(keysPerWindow(300, 0), 1)
  // 200 CPM, 300 ms: the next key falls in the window half the time.
  assert.ok(Math.abs(keysPerWindow(300, 300) - 1.5) < 1e-9)
  let seed = 11
  const rnd = () => ((seed = (seed * 16807) % 2147483647) / 2147483647)
  for (const [keyMs, windowMs] of [[300, 300], [150, 300], [60, 300], [300, 1000], [10, 300]]) {
    let windows = 0
    let keys = 0
    let open = -Infinity
    let t = 0
    for (let i = 0; i < 200_000; i++) {
      if (t >= open + windowMs) {
        windows++
        open = t
      }
      keys++
      t += keyMs * (0.5 + rnd())
    }
    const sim = keys / windows
    assert.ok(Math.abs(keysPerWindow(keyMs, windowMs) - sim) < 0.03 * sim, `${keyMs}/${windowMs}: ${keysPerWindow(keyMs, windowMs)} vs ${sim}`)
  }
})

test('the plan counts one UPDATE per window; COALESCE_MS=0 is more load than tier 1k', () => {
  const batched = estimate(loadConfig({ TIER: '1k' }))
  const perKey = estimate(loadConfig({ TIER: '1k', COALESCE_MS: '0', CONFIRM_COST: 'yes' }))
  // 200 CPM in 300 ms windows: 1.5 keys per UPDATE.
  assert.ok(Math.abs(perKey.per.editor.updates / batched.per.editor.updates - 1.5) < 1e-9)
  assert.ok(batched.updatesPerS < perKey.updatesPerS)
  assert.equal(batched.httpPerS, perKey.httpPerS)
  // The safety switch measures against tier 1k's defaults, batching included.
  assert.throws(() => loadConfig({ TIER: '1k', COALESCE_MS: '0' }), /CONFIRM_COST=yes/)
  assert.doesNotThrow(() => loadConfig({ TIER: '1k', COALESCE_MS: '1000' }))
  assert.throws(() => loadConfig({ TIER: '1k', COALESCE_MS: '-1' }), /COALESCE_MS/)
})
