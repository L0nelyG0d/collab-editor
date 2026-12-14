// Checks the hand-written Yjs updates of k6/yjs.js with the real Yjs the
// editor uses. Run from the repository root after `npm ci` in frontend/:
//   node --test docs/load-testing/test/
import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import { test } from 'node:test'

import { BODY_FIELD, Writer, awarenessUpdate, standaloneParagraph } from '../k6/yjs.js'

const require = createRequire(new URL('../../../frontend/package.json', import.meta.url))
const Y = require('yjs')
const awarenessProtocol = require('y-protocols/awareness')

/** The body as y-prosemirror reads it: one string per paragraph. */
function paragraphs(doc) {
  return doc
    .getXmlFragment(BODY_FIELD)
    .toArray()
    .map((el) => {
      assert.ok(el instanceof Y.XmlElement)
      assert.equal(el.nodeName, 'paragraph')
      return el
        .toArray()
        .map((t) => {
          assert.ok(t instanceof Y.XmlText)
          return t.toString()
        })
        .join('')
    })
}

function apply(doc, update) {
  Y.applyUpdate(doc, update)
  // Nothing may wait for a missing dependency.
  assert.equal(doc.store.pendingStructs, null)
  assert.equal(doc.store.pendingDs, null)
}

test('paragraphs and typing decode as y-prosemirror paragraphs', () => {
  const w = new Writer(1234)
  const doc = new Y.Doc()
  apply(doc, w.paragraph('Hello'))
  apply(doc, w.type(','))
  apply(doc, w.type(' world'))
  apply(doc, w.paragraph('Second line with ünïcödé and emoji 🚀'))
  apply(doc, w.type('!'))
  assert.deepEqual(paragraphs(doc), ['Hello, world', 'Second line with ünïcödé and emoji 🚀!'])
})

test('client ids and clocks past one varint byte still decode', () => {
  const w = new Writer(0xfffffffe)
  const doc = new Y.Doc()
  const long = 'x'.repeat(300)
  apply(doc, w.paragraph(long))
  for (let i = 0; i < 200; i++) apply(doc, w.type('y'))
  assert.deepEqual(paragraphs(doc), [long + 'y'.repeat(200)])
})

test('concurrent writers converge, in any order, with real editors', () => {
  const a = new Writer(11)
  const b = new Writer(22)
  const real = new Y.Doc()
  const p = new Y.XmlElement('paragraph')
  p.insert(0, [new Y.XmlText('typed in the browser')])
  real.getXmlFragment(BODY_FIELD).insert(0, [p])
  const base = Y.encodeStateAsUpdate(real)

  const updates = [a.paragraph('from a'), b.paragraph('from b'), a.type(' again'), b.type(' too')]
  const one = new Y.Doc()
  const two = new Y.Doc()
  apply(one, base)
  for (const u of updates) apply(one, u)
  for (const u of [...updates].reverse()) Y.applyUpdate(two, u)
  apply(two, base)
  assert.equal(two.store.pendingStructs, null)
  assert.deepEqual(paragraphs(one), paragraphs(two))
  assert.equal(paragraphs(one).length, 3)
  assert.ok(paragraphs(one).includes('from a again'))
  assert.ok(paragraphs(one).includes('from b too'))
  assert.ok(paragraphs(one).includes('typed in the browser'))
})

test('a standalone paragraph is a complete state on its own', () => {
  const doc = new Y.Doc()
  apply(doc, standaloneParagraph('saved version'))
  assert.deepEqual(paragraphs(doc), ['saved version'])
  // Applying it twice (restore twice) changes nothing.
  const twice = new Y.Doc()
  const u = standaloneParagraph('restored')
  apply(twice, u)
  apply(twice, u)
  assert.deepEqual(paragraphs(twice), ['restored'])
})

test('the encoding matches what Yjs itself writes', () => {
  const doc = new Y.Doc()
  doc.clientID = 77
  const p = new Y.XmlElement('paragraph')
  const t = new Y.XmlText()
  p.insert(0, [t])
  doc.transact(() => {
    doc.getXmlFragment(BODY_FIELD).insert(0, [p])
    t.insert(0, 'abc')
  })
  assert.deepEqual(Array.from(new Writer(77).paragraph('abc')), Array.from(Y.encodeStateAsUpdate(doc)))
})

test('awareness updates decode with y-protocols', () => {
  const doc = new Y.Doc()
  const awareness = new awarenessProtocol.Awareness(doc)
  const state = { user: { id: 42, name: 'lt-user', color: '#2563eb' } }
  awarenessProtocol.applyAwarenessUpdate(awareness, awarenessUpdate(123456789, 1, state), 'remote')
  assert.deepEqual(awareness.getStates().get(123456789), state)
  awarenessProtocol.applyAwarenessUpdate(awareness, awarenessUpdate(123456789, 2, { user: { id: 42, name: 'renamed' } }), 'remote')
  assert.equal(awareness.getStates().get(123456789).user.name, 'renamed')
  awareness.destroy()
})
