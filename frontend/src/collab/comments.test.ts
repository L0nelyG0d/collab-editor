import { describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { addReply, COMMENTS_MAP, createThread, MAX_COMMENT_LENGTH, MAX_THREAD_ID_LENGTH, readThreads, resolveThread } from './comments'

const amara = { id: 1, name: 'amara' }
const tomas = { id: 2, name: 'tomas' }

function sync(a: Y.Doc, b: Y.Doc) {
  Y.applyUpdate(b, Y.encodeStateAsUpdate(a, Y.encodeStateVector(b)))
  Y.applyUpdate(a, Y.encodeStateAsUpdate(b, Y.encodeStateVector(a)))
}

describe('comment threads in Y.Map "comments"', () => {
  it('creates a thread with its first comment', () => {
    const doc = new Y.Doc()
    createThread(doc, { id: 't1', quote: 'the banks', author: amara, text: 'Source?', now: '2026-12-06T10:00:00Z' })
    expect(doc.getMap(COMMENTS_MAP).has('t1')).toBe(true)
    expect(readThreads(doc)).toEqual([
      {
        id: 't1',
        quote: 'the banks',
        resolved: false,
        createdAt: '2026-12-06T10:00:00Z',
        comments: [{ id: expect.any(String), author: amara, text: 'Source?', createdAt: '2026-12-06T10:00:00Z' }],
      },
    ])
  })

  it('keeps both replies when two people reply at the same time', () => {
    const a = new Y.Doc()
    const b = new Y.Doc()
    createThread(a, { id: 't1', quote: 'q', author: amara, text: 'first', now: '2026-12-06T10:00:00Z' })
    sync(a, b)
    addReply(a, 't1', { author: amara, text: 'from amara', now: '2026-12-06T10:01:00Z' })
    addReply(b, 't1', { author: tomas, text: 'from tomas', now: '2026-12-06T10:01:00Z' })
    sync(a, b)
    const texts = readThreads(a)[0].comments.map((c) => c.text)
    expect(texts).toHaveLength(3)
    expect(texts).toEqual(expect.arrayContaining(['first', 'from amara', 'from tomas']))
    expect(readThreads(b)).toEqual(readThreads(a))
  })

  it('resolves a thread', () => {
    const doc = new Y.Doc()
    createThread(doc, { id: 't1', quote: 'q', author: amara, text: 'x', now: '2026-12-06T10:00:00Z' })
    resolveThread(doc, 't1')
    expect(readThreads(doc)[0].resolved).toBe(true)
  })

  it('orders threads oldest first', () => {
    const doc = new Y.Doc()
    createThread(doc, { id: 'b', quote: 'q', author: amara, text: 'later', now: '2026-12-06T11:00:00Z' })
    createThread(doc, { id: 'a', quote: 'q', author: amara, text: 'earlier', now: '2026-12-06T10:00:00Z' })
    expect(readThreads(doc).map((t) => t.id)).toEqual(['a', 'b'])
  })

  it('ignores malformed entries written by other clients', () => {
    const doc = new Y.Doc()
    const map = doc.getMap(COMMENTS_MAP)
    map.set('plain', 'not a thread')
    const bad = new Y.Map<unknown>()
    map.set('bad', bad)
    bad.set('quote', 42)
    bad.set('comments', new Y.Array())
    const mixed = new Y.Map<unknown>()
    map.set('mixed', mixed)
    mixed.set('quote', 'ok')
    mixed.set('createdAt', '2026-12-06T10:00:00Z')
    mixed.set('resolved', false)
    const comments = new Y.Array<unknown>()
    mixed.set('comments', comments)
    comments.push([
      { id: 'c1', author: { id: 2, name: 'tomas' }, text: 'valid', createdAt: '2026-12-06T10:00:00Z' },
      { id: 'c2', author: { id: 'x', name: 'tomas' }, text: 'bad author', createdAt: '2026-12-06T10:00:00Z' },
      { id: 'c3', author: { id: 3, name: 'lena' }, text: { html: '<b>' }, createdAt: '2026-12-06T10:00:00Z' },
      'garbage',
    ])
    expect(readThreads(doc).map((t) => [t.id, t.comments.map((c) => c.text)])).toEqual([['mixed', ['valid']]])
  })

  it.each([
    ['empty text', '   '],
    ['text over the limit', 'x'.repeat(MAX_COMMENT_LENGTH + 1)],
  ])('rejects %s', (_name, text) => {
    const doc = new Y.Doc()
    expect(() => createThread(doc, { id: 't', quote: 'q', author: amara, text, now: '2026-12-06T10:00:00Z' })).toThrow()
    expect(doc.getMap(COMMENTS_MAP).size).toBe(0)
  })

  it('skips thread ids longer than the limit', () => {
    const doc = new Y.Doc()
    const now = '2026-12-06T10:00:00Z'
    createThread(doc, { id: 'a'.repeat(MAX_THREAD_ID_LENGTH), quote: 'q', author: amara, text: 'kept', now })
    createThread(doc, { id: 'b'.repeat(MAX_THREAD_ID_LENGTH + 1), quote: 'q', author: amara, text: 'dropped', now })
    expect(MAX_THREAD_ID_LENGTH).toBe(64)
    expect(readThreads(doc).map((t) => t.comments[0].text)).toEqual(['kept'])
  })
})
