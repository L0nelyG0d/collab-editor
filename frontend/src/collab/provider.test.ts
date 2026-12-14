import { afterEach, describe, expect, it, vi } from 'vitest'
import { applyAwarenessUpdate, Awareness, encodeAwarenessUpdate } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { FakeWebSocket, SocketFactory } from '../test/fakeSync'
import { ManualTimers } from '../test/manualTimers'
import { CollabProvider, documentSocketUrl, type CollabProviderOptions, type StopReason } from './provider'
import { MAX_FRAME_BYTES, MsgType, type ClientMessage } from './protocol'

const URL = 'ws://localhost/api/documents/d1/ws'

const providers: CollabProvider[] = []
afterEach(() => {
  providers.splice(0).forEach((p) => p.destroy())
})

function setup(opts: Partial<CollabProviderOptions> = {}) {
  const sockets = new SocketFactory()
  const timers = new ManualTimers()
  const win = new EventTarget()
  const doc = opts.doc ?? new Y.Doc()
  const provider = new CollabProvider({
    url: URL,
    doc,
    createSocket: sockets.create,
    timers,
    random: () => 0,
    backoff: { baseMs: 1000, maxMs: 8000 },
    windowTarget: win,
    ...opts,
  })
  providers.push(provider)
  const statuses: string[] = []
  provider.on('status', (s) => statuses.push(s))
  const stopped: StopReason[] = []
  provider.on('stopped', (r) => stopped.push(r))
  return { provider, doc, sockets, timers, win, statuses, stopped }
}

/** Server-side data: a doc whose updates the fake server sends as STATE frames. */
function serverData(text: string) {
  const doc = new Y.Doc()
  doc.getText('t').insert(0, text)
  return { doc, update: Y.encodeStateAsUpdate(doc) }
}

/** Opens the socket and runs a full initial sync with the given STATE rows. */
function sync(ws: FakeWebSocket, rows: Uint8Array[] = [], lastSeq = rows.length) {
  ws.open()
  rows.forEach((update, i) => ws.receive({ type: MsgType.STATE, seq: i + 1, update }))
  ws.receive({ type: MsgType.SYNC_DONE, seq: lastSeq })
}

const updates = (ws: FakeWebSocket) =>
  ws.messages.filter((m): m is Extract<ClientMessage, { type: 2 }> => m.type === MsgType.UPDATE)
const compacts = (ws: FakeWebSocket) =>
  ws.messages.filter((m): m is Extract<ClientMessage, { type: 6 }> => m.type === MsgType.COMPACT)

describe('CollabProvider: initial sync', () => {
  it('connects to the document URL with binary frames and applies STATE rows', () => {
    const { provider, doc, sockets, statuses } = setup()
    const ws = sockets.last
    expect(ws.url).toBe(URL)
    expect(ws.binaryType).toBe('arraybuffer')
    expect(provider.status).toBe('syncing')

    const a = serverData('hello')
    const b = new Y.Doc()
    Y.applyUpdate(b, a.update)
    b.getText('t').insert(5, ' world')
    const synced = vi.fn()
    provider.on('synced', synced)

    sync(ws, [a.update, Y.encodeStateAsUpdate(b, Y.encodeStateVector(a.doc))])

    expect(doc.getText('t').toString()).toBe('hello world')
    expect(synced).toHaveBeenCalledOnce()
    expect(provider.status).toBe('saved')
    expect(statuses.at(-1)).toBe('saved')
    expect(updates(ws)).toHaveLength(0) // nothing local to send
  })

  it('does not echo server data back', () => {
    const { sockets } = setup()
    const ws = sockets.last
    sync(ws, [serverData('x').update])
    ws.receive({ type: MsgType.UPDATE, seq: 2, update: serverData('y').update })
    expect(updates(ws)).toHaveLength(0)
  })
})

it('accepts only ACKs during a leave drain', async () => {
  const { provider, doc, sockets } = setup()
  const ws = sockets.last
  sync(ws)
  ws.receive({ type: MsgType.COMPACT_REQUEST, seq: 1 })
  doc.getText('t').insert(0, 'local')
  const leaving = provider.leave()
  const sent = updates(ws)[0]
  const remote = serverData('remote')
  ws.receive({ type: MsgType.UPDATE, seq: 1, update: remote.update })
  ws.receive({ type: MsgType.COMPACT_REQUEST, seq: 1 })
  ws.receive({ type: MsgType.STATE, seq: 1, update: remote.update })
  ws.receive({ type: MsgType.SYNC_DONE, seq: 1 })

  expect(doc.getText('t').toString()).toBe('local')
  expect(compacts(ws)).toHaveLength(0)
  expect(ws.closedByClient).toBeNull()
  ws.receive({ type: MsgType.ACK, messageId: sent.messageId, seq: 1 })
  await expect(leaving).resolves.toBe(true)
  expect(compacts(ws)).toHaveLength(0)
  remote.doc.destroy()
})

describe('CollabProvider: offline diff after SYNC_DONE', () => {
  it('sends local edits the server lacks as one UPDATE, without the server’s own data', () => {
    const local = new Y.Doc()
    local.getText('t').insert(0, 'mine ')
    const { sockets, provider } = setup({ doc: local })
    const ws = sockets.last
    const server = serverData('theirs')

    sync(ws, [server.update])

    const sent = updates(ws)
    expect(sent).toHaveLength(1)
    expect(provider.status).toBe('syncing') // waiting for the ack
    // Every struct in the diff is ours.
    const decoded = Y.decodeUpdate(sent[0].update)
    expect(decoded.structs.every((s) => s.id.client === local.clientID)).toBe(true)
    // Applying it to the server's data yields both edits.
    Y.applyUpdate(server.doc, sent[0].update)
    expect(server.doc.getText('t').toString()).toBe(local.getText('t').toString())
    expect(server.doc.getText('t').toString()).toContain('mine ')

    ws.receive({ type: MsgType.ACK, messageId: sent[0].messageId, seq: 2 })
    expect(provider.status).toBe('saved')
  })

  it('sends a delete-only offline edit', () => {
    const server = serverData('keep this')
    const local = new Y.Doc()
    Y.applyUpdate(local, server.update)
    local.getText('t').delete(0, 5) // no new inserts, only a delete
    const { sockets } = setup({ doc: local })
    const ws = sockets.last
    sync(ws, [server.update])

    expect(updates(ws)).toHaveLength(1)
    Y.applyUpdate(server.doc, updates(ws)[0].update)
    expect(server.doc.getText('t').toString()).toBe('this')
  })

  it('sends nothing when the server already has everything', () => {
    const server = serverData('same')
    const local = new Y.Doc()
    Y.applyUpdate(local, server.update)
    const { sockets, provider } = setup({ doc: local })
    sync(sockets.last, [server.update])
    expect(updates(sockets.last)).toHaveLength(0)
    expect(provider.status).toBe('saved')
  })

  it('re-sends an unacked update after a drop, unless the server committed it', () => {
    const { sockets, doc, timers } = setup()
    sync(sockets.last)
    doc.getText('t').insert(0, 'lost ack')
    timers.advance(300) // the coalescing window
    const first = updates(sockets.last)[0]
    sockets.last.serverClose(1006)
    timers.runNext()

    // Case 1: the server never committed it -> it comes back in the diff.
    sync(sockets.last)
    expect(updates(sockets.last)).toHaveLength(1)
    const resent = updates(sockets.last)[0]
    const check = new Y.Doc()
    Y.applyUpdate(check, resent.update)
    expect(check.getText('t').toString()).toBe('lost ack')

    // Case 2: the server did commit it -> STATE has it, nothing to send.
    sockets.last.serverClose(1006)
    timers.runNext()
    sync(sockets.last, [first.update])
    expect(updates(sockets.last)).toHaveLength(0)
  })

  it('keeps edits made while offline and reports unsaved changes', () => {
    const { sockets, doc, timers, provider } = setup()
    sync(sockets.last)
    sockets.last.serverClose(1006)
    expect(provider.status).toBe('offline')
    expect(provider.hasUnsavedChanges).toBe(false)

    doc.getText('t').insert(0, 'offline edit')
    expect(provider.hasUnsavedChanges).toBe(true)

    timers.runNext()
    sync(sockets.last)
    expect(updates(sockets.last)).toHaveLength(1)
    sockets.last.receive({ type: MsgType.ACK, messageId: updates(sockets.last)[0].messageId, seq: 1 })
    expect(provider.hasUnsavedChanges).toBe(false)
    expect(provider.status).toBe('saved')
  })
})

describe('CollabProvider: live updates and acks', () => {
  it('sends each window of changes with increasing message ids and is saved once all are acked', () => {
    const { sockets, doc, provider, timers } = setup()
    const ws = sockets.last
    sync(ws)

    doc.getText('t').insert(0, 'a')
    timers.advance(300)
    doc.getText('t').insert(1, 'b')
    timers.advance(300)
    const sent = updates(ws)
    expect(sent.map((m) => m.messageId)).toEqual([1, 2])
    expect(provider.status).toBe('syncing')

    ws.receive({ type: MsgType.ACK, messageId: 2, seq: 2 })
    expect(provider.status).toBe('syncing')
    ws.receive({ type: MsgType.ACK, messageId: 1, seq: 1 })
    expect(provider.status).toBe('saved')
  })

  it('does not send local changes before SYNC_DONE', () => {
    const { sockets, doc } = setup()
    const ws = sockets.last
    ws.open()
    doc.getText('t').insert(0, 'early')
    expect(updates(ws)).toHaveLength(0)
    ws.receive({ type: MsgType.SYNC_DONE, seq: 0 })
    expect(updates(ws)).toHaveLength(1) // delivered by the diff instead
  })

  it('never sends UPDATE as a viewer', () => {
    const { sockets, doc } = setup({ readOnly: true })
    const ws = sockets.last
    const local = doc.getText('t')
    local.insert(0, 'x')
    sync(ws)
    local.insert(0, 'y')
    expect(updates(ws)).toHaveLength(0)
  })

  it('does not call a viewer saved while edits from before the demotion never reached the server', () => {
    const { sockets, doc, provider } = setup({ readOnly: true })
    doc.getText('t').insert(0, 'x')
    sync(sockets.last)
    expect(provider.hasUnsavedChanges).toBe(true)
    expect(provider.status).toBe('syncing')
  })

  it('stops instead of sending a change over 1 MiB', () => {
    const { sockets, doc, stopped, timers, provider } = setup()
    sync(sockets.last)
    doc.getText('t').insert(0, 'x'.repeat(1024 * 1024 + 10))
    expect(updates(sockets.last)).toHaveLength(0)
    expect(stopped).toEqual(['too-large'])
    expect(provider.hasUnsavedChanges).toBe(true)
    timers.advance(60_000)
    expect(sockets.sockets).toHaveLength(1)
  })
})

describe('CollabProvider: compaction', () => {
  it('answers COMPACT_REQUEST with the echoed seq and the full state', () => {
    const { sockets, doc } = setup()
    const ws = sockets.last
    sync(ws, [serverData('abc').update])
    doc.getText('t').insert(3, 'd')
    ws.receive({ type: MsgType.ACK, messageId: 1, seq: 2 })

    ws.receive({ type: MsgType.COMPACT_REQUEST, seq: 2 })

    const [compact] = compacts(ws)
    expect(compact.seq).toBe(2)
    const restored = new Y.Doc()
    Y.applyUpdate(restored, compact.update)
    expect(restored.getText('t').toString()).toBe('abcd')
  })

  it('waits until it has every row up to the requested seq', () => {
    const { sockets } = setup()
    const ws = sockets.last
    sync(ws, [serverData('a').update], 1)
    ws.receive({ type: MsgType.COMPACT_REQUEST, seq: 3 })
    expect(compacts(ws)).toHaveLength(0)

    ws.receive({ type: MsgType.UPDATE, seq: 2, update: serverData('b').update })
    expect(compacts(ws)).toHaveLength(0)
    ws.receive({ type: MsgType.UPDATE, seq: 3, update: serverData('c').update })
    expect(compacts(ws).map((c) => c.seq)).toEqual([3])
  })

  it('ignores COMPACT_REQUEST as a viewer', () => {
    const { sockets } = setup({ readOnly: true })
    sync(sockets.last, [serverData('a').update])
    sockets.last.receive({ type: MsgType.COMPACT_REQUEST, seq: 1 })
    expect(compacts(sockets.last)).toHaveLength(0)
  })
})

describe('CollabProvider: close codes and reconnect', () => {
  it.each<[number, StopReason]>([
    [4403, 'forbidden'],
    [4404, 'deleted'],
    [1009, 'too-large'],
    [4422, 'storage-full'],
    [1002, 'protocol-error'],
  ])('close %i stops with %s and does not reconnect', (code, reason) => {
    const { sockets, timers, stopped, provider } = setup()
    sync(sockets.last)
    sockets.last.serverClose(code)

    expect(stopped).toEqual([reason])
    expect(provider.stopReason).toBe(reason)
    expect(provider.status).toBe('offline')
    timers.advance(10 * 60_000)
    expect(sockets.sockets).toHaveLength(1)
  })

  it.each([1000, 1001, 1006, 1011, 1012, 1013, 4000])('close %i reconnects after a backoff', (code) => {
    const { sockets, timers, stopped, provider } = setup()
    sync(sockets.last)
    sockets.last.serverClose(code)

    expect(stopped).toEqual([])
    expect(provider.status).toBe('offline')
    expect(sockets.sockets).toHaveLength(1)
    timers.advance(1000)
    expect(sockets.sockets).toHaveLength(2)
  })

  it('backs off exponentially up to the cap and resets after a sync', () => {
    const { sockets, timers } = setup()
    const delays: number[] = []
    for (let i = 0; i < 6; i++) {
      sockets.last.fail()
      delays.push(...timers.pendingDelays)
      timers.runNext()
    }
    // random() = 0 gives the lower half of each window: base*2^n / 2.
    expect(delays).toEqual([500, 1000, 2000, 4000, 4000, 4000])

    sync(sockets.last)
    sockets.last.serverClose(1006)
    expect(timers.pendingDelays).toEqual([500])
  })

  it('reports a connection that failed before opening', () => {
    const { sockets, provider } = setup()
    const failed = vi.fn()
    provider.on('connect-failed', failed)
    sockets.last.fail()
    expect(failed).toHaveBeenCalledOnce()

    provider.reconnect()
    sync(sockets.last)
    sockets.last.serverClose(1006)
    expect(failed).toHaveBeenCalledOnce() // a drop after opening is not a failed connect
  })

  it('reconnects at once when the browser comes back online', () => {
    const { sockets, win, timers } = setup()
    sync(sockets.last)
    win.dispatchEvent(new Event('offline'))
    expect(sockets.last.closedByClient).not.toBeNull()
    expect(sockets.sockets).toHaveLength(1)

    win.dispatchEvent(new Event('online'))
    expect(sockets.sockets).toHaveLength(2)
    expect(timers.pendingDelays).toEqual([])
  })

  it('reconnect() after a stop tries again', () => {
    const { sockets, provider } = setup()
    sync(sockets.last)
    sockets.last.serverClose(4403)
    provider.setReadOnly(true)
    provider.reconnect()
    expect(sockets.sockets).toHaveLength(2)
    expect(provider.stopReason).toBeNull()
  })

  it('reconnects after a malformed server frame', () => {
    const { sockets, timers } = setup()
    sync(sockets.last)
    sockets.last.receive(new Uint8Array([42]))
    expect(sockets.last.closedByClient).not.toBeNull()
    timers.runNext()
    expect(sockets.sockets).toHaveLength(2)
  })

  it('destroy() closes normally and never reconnects', () => {
    const { sockets, timers, provider } = setup()
    sync(sockets.last)
    provider.destroy()
    expect(sockets.last.closedByClient).toEqual({ code: 1000 })
    timers.advance(60_000)
    expect(sockets.sockets).toHaveLength(1)
  })
})

describe('CollabProvider: awareness', () => {
  it('sends local awareness, applies remote awareness and clears it on a drop', () => {
    const { sockets, provider } = setup()
    const ws = sockets.last
    sync(ws)
    provider.awareness.setLocalStateField('user', { name: 'amara', color: '#C2255C' })
    const sent = ws.messages.filter((m) => m.type === MsgType.AWARENESS)
    expect(sent.length).toBeGreaterThan(0)

    // Feed our own frame back as if it came from another client.
    const other = new Y.Doc()
    const remote = new Awareness(other)
    remote.setLocalStateField('user', { name: 'tomas', color: '#08775A' })
    ws.receive({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(remote, [other.clientID]) })
    expect(provider.awareness.getStates().get(other.clientID)).toMatchObject({ user: { name: 'tomas' } })

    ws.serverClose(1006)
    expect(provider.awareness.getStates().has(other.clientID)).toBe(false)
    remote.destroy()
  })

  it('introduces itself once to each newcomer, not on every update', () => {
    const { sockets, provider } = setup()
    const ws = sockets.last
    sync(ws)
    provider.awareness.setLocalStateField('user', { name: 'amara', color: '#C2255C' })
    const count = () => ws.messages.filter((m) => m.type === MsgType.AWARENESS).length
    const before = count()

    const other = new Y.Doc()
    const remote = new Awareness(other)
    remote.setLocalStateField('user', { name: 'tomas', color: '#08775A' })
    ws.receive({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(remote, [other.clientID]) })
    expect(count()).toBe(before + 1)

    remote.setLocalStateField('user', { name: 'tomas', color: '#08775A', typing: true })
    ws.receive({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(remote, [other.clientID]) })
    expect(count()).toBe(before + 1)
    remote.destroy()
  })

  it('restores its own state when a remote update overwrites its client id', () => {
    const { sockets, provider, doc, timers } = setup()
    const ws = sockets.last
    sync(ws)
    provider.awareness.setLocalStateField('user', { id: 1, name: 'amara', color: '#C2255C' })
    const sentBefore = ws.messages.filter((m) => m.type === MsgType.AWARENESS).length

    const spoof = new Awareness(new Y.Doc())
    spoof.clientID = doc.clientID
    for (let i = 0; i < 10; i++) spoof.setLocalState({ user: { id: 1, name: 'mallory', color: '#000000' } })
    ws.receive({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(spoof, [doc.clientID]) })
    spoof.destroy()

    expect(provider.awareness.getLocalState()).toMatchObject({ user: { name: 'amara' } })
    // …and tells the room (within the coalescing window), so every peer drops the forged entry.
    timers.advance(300)
    expect(ws.messages.filter((m) => m.type === MsgType.AWARENESS).length).toBeGreaterThan(sentBefore)
  })

  it('stays visible when a leave prompt is cancelled and leaves the room only when the page goes away', () => {
    const { sockets, provider, win } = setup()
    sync(sockets.last)
    provider.awareness.setLocalStateField('user', { name: 'amara', color: '#C2255C' })

    // beforeunload can be cancelled ("Leave site?" -> Stay): never remove ourselves there.
    win.dispatchEvent(new Event('beforeunload'))
    expect(provider.awareness.getLocalState()).toMatchObject({ user: { name: 'amara' } })

    win.dispatchEvent(new Event('pagehide'))
    expect(provider.awareness.getLocalState()).toBeNull()

    // Back from the back/forward cache: show ourselves again.
    win.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }))
    expect(provider.awareness.getLocalState()).toMatchObject({ user: { name: 'amara' } })
  })

  it('stays stopped after stopIncompatible: reconnect and online do nothing', () => {
    const { sockets, provider, win, stopped } = setup()
    sync(sockets.last)
    provider.stopIncompatible()
    expect(stopped).toEqual(['incompatible'])
    provider.reconnect()
    win.dispatchEvent(new Event('online'))
    expect(sockets.sockets).toHaveLength(1)
    expect(provider.stopReason).toBe('incompatible')
  })

  it('announces the local user when the socket opens', () => {
    const { sockets, provider } = setup({ connect: false })
    provider.awareness.setLocalStateField('user', { name: 'amara', color: '#C2255C' })
    provider.connect()
    sockets.last.open()
    expect(sockets.last.messages.some((m) => m.type === MsgType.AWARENESS)).toBe(true)
  })
})

describe('CollabProvider: coalescing outgoing updates (#181)', () => {
  const text = (updates: Uint8Array[]) => {
    const d = new Y.Doc()
    updates.forEach((u) => Y.applyUpdate(d, u))
    return d.getText('t').toString()
  }
  /** One keystroke (one Yjs transaction) per character. */
  const typeAt = (doc: Y.Doc, s: string) => {
    for (const ch of s) doc.getText('t').insert(doc.getText('t').length, ch)
  }
  /** One change (one Yjs transaction), as a paste. */
  const paste = (doc: Y.Doc, s: string) => doc.getText('t').insert(doc.getText('t').length, s)

  it('sends 20 characters typed within 300 ms as one UPDATE frame', () => {
    const { sockets, doc, timers } = setup()
    const ws = sockets.last
    sync(ws)
    for (const ch of 'twenty characters!!!') {
      typeAt(doc, ch)
      timers.advance(10) // 20 keys in 200 ms
    }
    expect(updates(ws)).toHaveLength(0) // still inside the window
    timers.advance(100)
    expect(updates(ws)).toHaveLength(1)
    expect(text(updates(ws).map((m) => m.update))).toBe('twenty characters!!!')
  })

  it('sends about 10 frames, not 60, for 3 s of continuous typing', () => {
    const { sockets, doc, timers } = setup()
    const ws = sockets.last
    sync(ws)
    let typed = ''
    for (let i = 0; i < 60; i++) {
      const ch = String.fromCharCode(97 + (i % 26))
      typeAt(doc, ch)
      typed += ch
      timers.advance(50) // 20 keys per second
    }
    timers.advance(300)
    const sent = updates(ws)
    expect(sent.length).toBeGreaterThanOrEqual(9)
    expect(sent.length).toBeLessThanOrEqual(11)
    expect(text(sent.map((m) => m.update))).toBe(typed)
  })

  it('splits buffered changes that together pass the frame limit, and drops none', () => {
    const { sockets, doc, timers, stopped, provider } = setup()
    const ws = sockets.last
    sync(ws)
    const chunk = 300 * 1024
    for (let i = 0; i < 5; i++) paste(doc, String(i) + 'x'.repeat(chunk))
    timers.advance(300)
    const sent = updates(ws)
    expect(stopped).toEqual([])
    expect(sent.length).toBeGreaterThan(1)
    for (const m of ws.sent.filter((f) => f[0] === MsgType.UPDATE)) expect(m.byteLength).toBeLessThanOrEqual(MAX_FRAME_BYTES)
    expect(text(sent.map((m) => m.update))).toBe(doc.getText('t').toString())
    sent.forEach((m, i) => ws.receive({ type: MsgType.ACK, messageId: m.messageId, seq: i + 1 }))
    expect(provider.status).toBe('saved')
  })

  it('still stops on a single change over the limit, after sending the small ones before it', () => {
    const { sockets, doc, stopped, provider } = setup()
    const ws = sockets.last
    sync(ws)
    typeAt(doc, 'ok')
    doc.getText('t').insert(2, 'x'.repeat(MAX_FRAME_BYTES + 10))
    expect(text(updates(ws).map((m) => m.update))).toBe('ok')
    expect(stopped).toEqual(['too-large'])
    expect(provider.hasUnsavedChanges).toBe(true)
  })

  it('sends buffered edits at once when the page is hidden or goes away', () => {
    const { sockets, doc, win } = setup()
    const ws = sockets.last
    sync(ws)
    typeAt(doc, 'ab')
    const hidden = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    try {
      win.dispatchEvent(new Event('visibilitychange'))
    } finally {
      hidden.mockRestore()
    }
    expect(text(updates(ws).map((m) => m.update))).toBe('ab')

    typeAt(doc, 'cd')
    win.dispatchEvent(new Event('pagehide'))
    expect(updates(ws)).toHaveLength(2)
    expect(text(updates(ws).map((m) => m.update))).toBe('abcd')
  })

  it('does not flush when the page becomes visible', () => {
    const { sockets, doc, win } = setup()
    sync(sockets.last)
    typeAt(doc, 'ab')
    const visible = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    try {
      win.dispatchEvent(new Event('visibilitychange'))
    } finally {
      visible.mockRestore()
    }
    expect(updates(sockets.last)).toHaveLength(0)
  })

  it('counts buffered edits as unsaved and shows saved only after the last one is acked', () => {
    const { sockets, doc, timers, provider, statuses } = setup()
    const ws = sockets.last
    sync(ws)
    expect(provider.status).toBe('saved')

    typeAt(doc, 'a')
    // Nothing sent yet, but the log-out guard and the status line must see it.
    expect(updates(ws)).toHaveLength(0)
    expect(provider.hasUnsavedChanges).toBe(true)
    expect(provider.status).toBe('syncing')
    expect(statuses.at(-1)).toBe('syncing')

    timers.advance(300)
    const [first] = updates(ws)
    typeAt(doc, 'b') // buffered while the first frame waits for its ack
    ws.receive({ type: MsgType.ACK, messageId: first.messageId, seq: 1 })
    expect(provider.status).toBe('syncing')

    timers.advance(300)
    const second = updates(ws)[1]
    expect(provider.status).toBe('syncing')
    ws.receive({ type: MsgType.ACK, messageId: second.messageId, seq: 2 })
    expect(provider.status).toBe('saved')
    expect(provider.hasUnsavedChanges).toBe(false)
  })

  it('sends buffered edits before answering a COMPACT_REQUEST', () => {
    const { sockets, doc } = setup()
    const ws = sockets.last
    sync(ws, [serverData('abc').update])
    typeAt(doc, 'd')
    ws.receive({ type: MsgType.COMPACT_REQUEST, seq: 1 })
    const types = ws.messages.map((m) => m.type).filter((t) => t !== MsgType.AWARENESS)
    expect(types).toEqual([MsgType.UPDATE, MsgType.COMPACT])
  })

  it('sends buffered edits before a deliberate disconnect', () => {
    const { sockets, doc, provider } = setup()
    const ws = sockets.last
    sync(ws)
    typeAt(doc, 'bye')
    provider.disconnect()
    expect(text(updates(ws).map((m) => m.update))).toBe('bye')
    expect(ws.closedByClient).toEqual({ code: 1000 })
  })

  it('delivers edits buffered when the connection drops through the diff after reconnecting', () => {
    const { sockets, doc, timers, provider } = setup()
    sync(sockets.last)
    typeAt(doc, 'kept')
    sockets.last.serverClose(1006)
    expect(provider.hasUnsavedChanges).toBe(true)
    expect(updates(sockets.sockets[0])).toHaveLength(0)

    timers.runNext() // backoff; the window's timer is gone with the socket
    expect(sockets.sockets).toHaveLength(2)
    sync(sockets.last)
    expect(text(updates(sockets.last).map((m) => m.update))).toBe('kept')
    expect(timers.pendingDelays).toEqual([])
  })

  it('never sends buffered edits once the session became read-only', () => {
    const { sockets, doc, timers, provider } = setup()
    sync(sockets.last)
    typeAt(doc, 'x')
    provider.setReadOnly(true)
    timers.advance(300)
    expect(updates(sockets.last)).toHaveLength(0)
    expect(provider.hasUnsavedChanges).toBe(true)
  })

  it('takes the window from the options', () => {
    const { sockets, doc, timers } = setup({ coalesceMs: 50 })
    sync(sockets.last)
    typeAt(doc, 'ab')
    timers.advance(49)
    expect(updates(sockets.last)).toHaveLength(0)
    timers.advance(1)
    expect(updates(sockets.last)).toHaveLength(1)
  })

  it('sends at most one AWARENESS frame per window, with the last state', () => {
    const { sockets, provider, timers } = setup()
    const ws = sockets.last
    sync(ws)
    // Skip the introduction sent when the socket opened.
    const intro = ws.messages.length
    const awareness = () => ws.messages.slice(intro).filter((m) => m.type === MsgType.AWARENESS)
    for (let i = 0; i < 10; i++) {
      provider.awareness.setLocalStateField('cursor', { pos: i })
      timers.advance(20)
    }
    timers.advance(300)
    expect(awareness()).toHaveLength(1)
    const peer = new Awareness(new Y.Doc())
    const [frame] = awareness()
    if (frame.type !== MsgType.AWARENESS) throw new Error('unreachable')
    applyAwarenessUpdate(peer, frame.update, 'test')
    expect(peer.getStates().get(provider.doc.clientID)).toMatchObject({ cursor: { pos: 9 } })
    peer.destroy()
  })

  it('still removes its cursor at once when the page goes away', () => {
    const { sockets, provider, win, timers } = setup()
    const ws = sockets.last
    sync(ws)
    provider.awareness.setLocalStateField('user', { name: 'amara', color: '#C2255C' })
    timers.advance(300)
    const before = ws.messages.filter((m) => m.type === MsgType.AWARENESS).length
    win.dispatchEvent(new Event('pagehide'))
    expect(ws.messages.filter((m) => m.type === MsgType.AWARENESS)).toHaveLength(before + 1)
  })
})

describe('documentSocketUrl', () => {
  it.each([
    [{ protocol: 'http:', host: 'localhost:5173' }, 'ws://localhost:5173/api/documents/a%2Fb/ws'],
    [{ protocol: 'https:', host: 'editor.example' }, 'wss://editor.example/api/documents/a%2Fb/ws'],
  ])('%j', (loc, url) => {
    expect(documentSocketUrl('a/b', loc)).toBe(url)
  })
})

