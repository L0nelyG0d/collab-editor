import { describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { MemoryDocStore } from '../test/memoryDocStore'
import { lazyLocalStore } from './lazyStore'

describe('lazyLocalStore', () => {
  it('loads the real store on first use and applies the stored copy', async () => {
    const real = new MemoryDocStore()
    const seed = new Y.Doc()
    real.open(1, 'd', seed)
    await Promise.resolve()
    seed.getText('t').insert(0, 'kept')
    let loads = 0
    const store = lazyLocalStore(async () => (loads++, real))
    expect(loads).toBe(0)
    const doc = new Y.Doc()
    await store.open(1, 'd', doc).whenLoaded
    expect(doc.getText('t').toString()).toBe('kept')
    await store.clearAll()
    expect(loads).toBe(1)
    expect(real.data.size).toBe(0)
  })

  it('does not open a document that was closed before the store loaded', async () => {
    const real = new MemoryDocStore()
    const store = lazyLocalStore(async () => real)
    const doc = new Y.Doc()
    const handle = store.open(1, 'd', doc)
    handle.destroy()
    await handle.whenLoaded
    doc.getText('t').insert(0, 'not stored')
    expect(real.data.size).toBe(0)
  })
})
