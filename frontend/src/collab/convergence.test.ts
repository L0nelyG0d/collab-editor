import { afterEach, describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { FakeSyncServer, SocketFactory } from '../test/fakeSync'
import { ManualTimers } from '../test/manualTimers'
import { CollabProvider } from './provider'

/** Real providers talking to one in-memory server that follows the protocol. */
function room() {
  const server = new FakeSyncServer()
  const timers = new ManualTimers()
  const clients: { doc: Y.Doc; provider: CollabProvider; sockets: SocketFactory }[] = []

  function join(role: 'editor' | 'viewer' = 'editor') {
    const doc = new Y.Doc()
    const sockets = new SocketFactory()
    sockets.onCreate = (ws) => server.accept(ws, role)
    const provider = new CollabProvider({
      url: 'ws://test/api/documents/d/ws',
      doc,
      readOnly: role === 'viewer',
      createSocket: sockets.create,
      timers,
      random: () => 0,
      // Reconnects after 1 s, well after the 300 ms coalescing window.
      backoff: { baseMs: 2000, maxMs: 8000 },
      windowTarget: null,
    })
    const client = { doc, provider, sockets }
    clients.push(client)
    server.flush()
    return client
  }

  /** Lets every client's coalescing window (300 ms) end, then delivers everything. */
  function settle() {
    timers.advance(300)
    server.flush()
  }

  return { server, timers, clients, join, settle }
}

const text = (doc: Y.Doc) => doc.getText('t').toString()

let cleanup: (() => void)[] = []
afterEach(() => {
  cleanup.forEach((f) => f())
  cleanup = []
})

function track(r: ReturnType<typeof room>) {
  cleanup.push(() => r.clients.forEach((c) => c.provider.destroy()))
  return r
}

describe('two documents converge', () => {
  it('through concurrent edits at the same position', () => {
    const r = track(room())
    const a = r.join()
    const b = r.join()

    a.doc.getText('t').insert(0, 'Hello')
    r.settle()
    // Both type at the end at the same time, before seeing each other.
    a.doc.getText('t').insert(5, ' from A')
    b.doc.getText('t').insert(5, ' from B')
    r.settle()

    expect(text(a.doc)).toBe(text(b.doc))
    expect(text(a.doc)).toContain(' from A')
    expect(text(a.doc)).toContain(' from B')
    expect(text(r.server.storedDoc())).toBe(text(a.doc))
    expect(a.provider.status).toBe('saved')
    expect(b.provider.status).toBe('saved')
  })

  it('after one of them edits offline and reconnects', () => {
    const r = track(room())
    const a = r.join()
    const b = r.join()
    a.doc.getText('t').insert(0, 'shared ')
    r.settle()

    // A loses its connection (not a stop code) and keeps writing.
    r.server.drop([...r.server.conns].find((c) => c.ws === a.sockets.last)!, 1006)
    r.settle()
    expect(a.provider.status).toBe('offline')
    a.doc.getText('t').insert(7, 'offline-A ')
    b.doc.getText('t').insert(0, 'online-B ')
    r.settle()
    expect(text(a.doc)).not.toContain('online-B')

    r.timers.runNext() // backoff elapses, A reconnects
    r.settle()

    expect(text(a.doc)).toBe(text(b.doc))
    expect(text(a.doc)).toContain('offline-A')
    expect(text(a.doc)).toContain('online-B')
    expect(a.provider.status).toBe('saved')
  })

  it('when a late joiner loads after compaction', () => {
    const r = track(room())
    r.server.compactAfter = 3
    const a = r.join()
    const b = r.join()
    for (let i = 0; i < 6; i++) {
      const writer = i % 2 ? a : b
      writer.doc.getText('t').insert(0, String(i))
      r.settle()
    }
    expect(r.server.snapshot).not.toBeNull()
    expect(r.server.log.length).toBeLessThan(6)

    const c = r.join()
    expect(text(c.doc)).toBe(text(a.doc))
    expect(text(c.doc)).toHaveLength(6)
  })

  it('a viewer receives edits but never writes', () => {
    const r = track(room())
    const a = r.join()
    const v = r.join('viewer')
    a.doc.getText('t').insert(0, 'for your eyes')
    r.settle()
    expect(text(v.doc)).toBe('for your eyes')
    expect(v.provider.stopReason).toBeNull()
    expect(r.server.log).toHaveLength(1)
  })
})
