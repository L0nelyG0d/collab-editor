import { act, render, renderHook, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { applyAwarenessUpdate, Awareness, encodeAwarenessUpdate } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { People } from '../editor/People'
import { offlineProfile } from '../lib/offlineProfile'
import { FakeSyncServer, FakeWebSocket } from '../test/fakeSync'
import { MemoryDocStore } from '../test/memoryDocStore'
import { inkFor } from './inks'
import type { LocalDocStore } from './localStore'
import { useCollabSession, usePeers } from './useCollab'

const cleanups: (() => void)[] = []
afterEach(() => cleanups.splice(0).forEach((f) => f()))

const ME = { id: 1, name: 'amara' }

function Harness({ awareness }: { awareness: Awareness }) {
  return <People peers={usePeers(awareness, ME)} />
}

/** A local awareness (me = amara, id 1) and a way to deliver states from other clients. */
function setup() {
  const local = new Awareness(new Y.Doc())
  local.setLocalStateField('user', { id: 1, name: 'amara', color: inkFor(1) })
  cleanups.push(() => local.destroy())
  const deliver = (state: Record<string, unknown>) => {
    const other = new Awareness(new Y.Doc())
    other.setLocalState(state)
    act(() => applyAwarenessUpdate(local, encodeAwarenessUpdate(other, [other.clientID]), 'remote'))
    other.destroy()
  }
  /** A remote update that claims to be from my own Yjs client id. */
  const deliverAsMyClientId = (state: Record<string, unknown>) => {
    const other = new Awareness(new Y.Doc())
    other.clientID = local.clientID
    other.doc.clientID = local.clientID
    // Make the remote clock newer than mine so applyAwarenessUpdate would accept it.
    for (let i = 0; i < 5; i++) other.setLocalState(state)
    act(() => applyAwarenessUpdate(local, encodeAwarenessUpdate(other, [other.clientID]), 'remote'))
    other.destroy()
  }
  render(<Harness awareness={local} />)
  const list = () => screen.getByRole('list', { name: 'People in this document' })
  const person = (name: string) => within(list()).getByText(name).closest('li')!
  return { local, deliver, deliverAsMyClientId, list, person }
}

describe('People and usePeers: remote awareness is untrusted', () => {
  it('derives a remote person’s ink from their id and never uses their colour string', () => {
    const { deliver, person } = setup()
    deliver({ user: { id: 2, name: 'tomas', color: 'url(http://attacker.example/leak)' } })
    const li = person('tomas')
    expect(li.style.getPropertyValue('--person-ink')).toBe(inkFor(2))
    expect(li.getAttribute('style')).not.toMatch(/url\(/)
  })

  it('keeps my own entry when another client claims my user id', () => {
    const { deliver, list } = setup()
    deliver({ user: { id: 1, name: 'mallory', color: '#000000' } })
    const items = within(list()).getAllByRole('listitem')
    expect(items).toHaveLength(1)
    expect(items[0]).toHaveTextContent('amara (you)')
    expect(list()).not.toHaveTextContent('mallory')
  })

  it('never lets a remote update for my client id replace my entry', () => {
    const { deliverAsMyClientId, list } = setup()
    deliverAsMyClientId({ user: { id: 1, name: 'mallory', color: '#000000' } })
    expect(within(list()).getAllByRole('listitem')[0]).toHaveTextContent('amara (you)')
    expect(list()).not.toHaveTextContent('mallory')
  })

  it('ignores remote states that are not a well-formed user', () => {
    const { deliver, list } = setup()
    const color = '#08775A' // a valid colour, so only the id and name decide
    for (const user of [{ id: '2', name: 'x' }, { id: 2.5, name: 'x' }, { id: -3, name: 'x' }, { id: 3 }, { id: 4, name: '' }, { id: 5, name: 'y'.repeat(200) }]) {
      deliver({ user: { ...user, color } })
    }
    expect(within(list()).getAllByRole('listitem')).toHaveLength(1)
  })

  it('lists a remote person once even with two tabs open', () => {
    const { deliver, list } = setup()
    deliver({ user: { id: 2, name: 'tomas', color: '#08775A' } })
    deliver({ user: { id: 2, name: 'tomas', color: '#08775A' } })
    expect(within(list()).getAllByText('tomas')).toHaveLength(1)
  })
})

describe('useCollabSession: the unsynced mark', () => {
  const USER = 1
  const DOC = 'doc-1'
  const mark = `collab:unsynced:${USER}:${DOC}`

  async function editInsideWindow() {
    localStorage.removeItem(mark)
    const store = new MemoryDocStore()
    const server = new FakeSyncServer()
    const socket = new FakeWebSocket('ws://test/api/documents/doc-1/ws')
    const createSocket = () => socket
    const { result, unmount } = renderHook(() =>
      useCollabSession(DOC, USER, createSocket, store, false),
    )
    // Open the connection and let the local copy settle before typing.
    server.accept(socket)
    act(() => server.flush())
    await waitFor(() => expect(result.current.local.ready).toBe(true))
    const { doc, provider } = result.current.session!
    expect(provider.isSynced).toBe(true)

    act(() => doc.getText('t').insert(0, 'before leaving'))
    expect(localStorage.getItem(mark)).not.toBeNull()
    expect(server.log).toHaveLength(0)
    return { doc, server, socket, store, unmount }
  }

  it('clears an unsynced mark after an edit flushed on leave is acknowledged (#227)', async () => {
    const { server, unmount } = await editInsideWindow()
    unmount()
    expect(localStorage.getItem(mark)).not.toBeNull()
    server.flush()

    await waitFor(() => expect(localStorage.getItem(mark)).toBeNull())
    const stored = server.storedDoc()
    expect(stored.getText('t').toString()).toBe('before leaving')
    stored.destroy()
  })

  it('keeps an unsynced mark and the local edit when the connection drops during leave (#227)', async () => {
    const { server, socket, store, unmount } = await editInsideWindow()
    unmount()
    // The client must still be waiting for an ACK when the connection drops.
    expect(socket.closedByClient).toBeNull()
    server.closeAll(1006)
    server.flush()

    expect(server.log).toHaveLength(0)
    expect(localStorage.getItem(mark)).not.toBeNull()
    const savedCopy = new Y.Doc()
    const handle = store.open(USER, DOC, savedCopy)
    await handle.whenLoaded
    expect(savedCopy.getText('t').toString()).toBe('before leaving')
    handle.destroy()
    savedCopy.destroy()
  })

  it('does not clear a reopened session’s newer unsynced mark when leave completes (#227)', async () => {
    const { server, socket, store, unmount } = await editInsideWindow()
    unmount()
    expect(socket.closedByClient).toBeNull()

    // Reopen without connecting the newer socket, so the old ACK cannot
    // acknowledge the new session's edit.
    const createSocket = (url: string) => new FakeWebSocket(url)
    const newer = renderHook(() => useCollabSession(DOC, USER, createSocket, store, false))
    await waitFor(() => expect(newer.result.current.local.ready).toBe(true))
    act(() => newer.result.current.session!.doc.getText('t').insert(0, 'new unsynced edit'))
    await act(async () => server.flush())

    expect(socket.closedByClient).toEqual({ code: 1000 })
    const stored = server.storedDoc()
    expect(stored.getText('t').toString()).toBe('before leaving')
    stored.destroy()
    expect(localStorage.getItem(mark)).not.toBeNull()
    newer.unmount()
  })

  it('keeps the shared mark when a different editor holds an unacked edit', async () => {
    localStorage.removeItem(mark)
    const store = new MemoryDocStore()
    const server = new FakeSyncServer()
    const open = () => {
      const socket = new FakeWebSocket('ws://test/api/documents/doc-1/ws')
      const createSocket = () => socket
      const hook = renderHook(() => useCollabSession(DOC, USER, createSocket, store, false))
      server.accept(socket)
      act(() => server.flush())
      return hook
    }
    const older = open()
    const newer = open()
    await waitFor(() => {
      expect(older.result.current.local.ready).toBe(true)
      expect(newer.result.current.local.ready).toBe(true)
    })

    // Both editors loaded the local copy before either edit. LocalStorage
    // events are not delivered here, and the older edit never leaves its buffer.
    act(() => older.result.current.session!.doc.getText('older').insert(0, 'still pending'))
    act(() => newer.result.current.session!.doc.getText('newer').insert(0, 'already acked'))
    newer.unmount()
    await act(async () => server.flush())

    const stored = server.storedDoc()
    expect(stored.getText('newer').toString()).toBe('already acked')
    expect(stored.getText('older').toString()).toBe('')
    expect(localStorage.getItem(mark)).not.toBeNull()
    stored.destroy()
    older.unmount()
    await act(async () => server.flush())
  })

  it('ends an earlier drain before discarding this document’s local copy', async () => {
    const { socket, store, unmount } = await editInsideWindow()
    unmount()
    expect(socket.closedByClient).toBeNull()

    const createSocket = (url: string) => new FakeWebSocket(url)
    const reopened = renderHook(() => useCollabSession(DOC, USER, createSocket, store, false))
    await act(async () => reopened.result.current.discardLocal())
    expect(socket.closedByClient).toEqual({ code: 1000 })
    reopened.unmount()
  })

  it('ignores a discard kept from before the document changed (#261)', async () => {
    const store = new MemoryDocStore()
    const createSocket = (url: string) => new FakeWebSocket(url)
    const hook = renderHook(({ id }) => useCollabSession(id, USER, createSocket, store, false), {
      initialProps: { id: DOC },
    })
    await waitFor(() => expect(hook.result.current.local.ready).toBe(true))
    const staleDiscard = hook.result.current.discardLocal

    hook.rerender({ id: 'doc-2' })
    await waitFor(() => expect(hook.result.current.local.ready).toBe(true))
    const other = hook.result.current.session!
    act(() => other.doc.getText('t').insert(0, 'doc-2 edit'))
    await act(async () => staleDiscard())

    expect(hook.result.current.session).toBe(other)
    // The doc-2 session is still attached to its local copy.
    const stored = store.data.get(`${USER}:doc-2`)!.length
    act(() => other.doc.getText('t').insert(0, 'later '))
    expect(store.data.get(`${USER}:doc-2`)!.length).toBe(stored + 1)
    hook.unmount()
  })

  it('ignores a discard kept from an editor that was closed and reopened (#261)', async () => {
    localStorage.removeItem(mark)
    const store = new MemoryDocStore()
    const createSocket = (url: string) => new FakeWebSocket(url)
    const closed = renderHook(() => useCollabSession(DOC, USER, createSocket, store, false))
    await waitFor(() => expect(closed.result.current.local.ready).toBe(true))
    const staleDiscard = closed.result.current.discardLocal
    closed.unmount()

    const reopened = renderHook(() => useCollabSession(DOC, USER, createSocket, store, false))
    await waitFor(() => expect(reopened.result.current.local.ready).toBe(true))
    act(() => reopened.result.current.session!.doc.getText('t').insert(0, 'new unsynced edit'))
    expect(localStorage.getItem(mark)).not.toBeNull()
    await act(async () => staleDiscard())

    expect(localStorage.getItem(mark)).not.toBeNull()
    expect(store.data.get(`${USER}:${DOC}`)).toBeDefined()
    reopened.unmount()
  })

  it('detaches the local copy as soon as leave starts', async () => {
    const { doc, server, store, unmount } = await editInsideWindow()
    unmount()
    const storedUpdates = [...store.data.get(`${USER}:${DOC}`)!]
    // Simulate a leftover editor callback while the socket still waits for its ACK.
    doc.getText('t').insert(0, 'late update')
    expect(store.data.get(`${USER}:${DOC}`)).toEqual(storedUpdates)
    await act(async () => server.flush())

    const stored = server.storedDoc()
    expect(stored.getText('t').toString()).toBe('before leaving')
    stored.destroy()
  })

  it('keeps the mark of offline edits loaded while read-only until a sync sends them, also when the role becomes editor without a reconnect (#95)', async () => {
    localStorage.clear()
    // The device holds an offline edit the server lacks, and remembers that.
    const store = new MemoryDocStore()
    const offline = new Y.Doc()
    offline.getText('t').insert(0, 'Offline only')
    store.data.set(`${USER}:${DOC}`, [Y.encodeStateAsUpdate(offline)])
    offlineProfile.setUnsynced(USER, DOC, true)

    // The stored copy is applied only after the server sync.
    let release = () => {}
    const held = new Promise<void>((r) => (release = r))
    const localStore: LocalDocStore = {
      open(userId, docId, doc) {
        let inner: ReturnType<LocalDocStore['open']> | null = null
        const whenLoaded = held.then(() => {
          inner = store.open(userId, docId, doc)
          return inner.whenLoaded
        })
        return { whenLoaded, destroy: () => inner?.destroy() }
      },
      clear: (userId, docId) => store.clear(userId, docId),
      clearAll: () => store.clearAll(),
    }
    const server = new FakeSyncServer({ autoFlush: true })
    const createSocket = (url: string) => {
      const ws = new FakeWebSocket(url)
      server.accept(ws, 'editor')
      return ws
    }
    const serverText = () => {
      const d = server.storedDoc()
      return d.getText('t').toString() + d.getText('new').toString()
    }

    const { result, rerender, unmount } = renderHook(
      ({ readOnly }) => useCollabSession(DOC, USER, createSocket, localStore, readOnly),
      { initialProps: { readOnly: true } },
    )
    await waitFor(() => expect(result.current.session?.provider.isSynced).toBe(true))
    release()
    await waitFor(() => expect(result.current.local.ready).toBe(true))
    const { doc, provider } = result.current.session!
    expect(doc.getText('t').toString()).toBe('Offline only')
    expect(localStorage.getItem(mark)).not.toBeNull()

    // The role becomes editor on the same connection: the stored edit is
    // still unsent, so an acked new edit must not clear the mark.
    rerender({ readOnly: false })
    // (In another field, so the server can apply it without the stored edit.)
    act(() => doc.getText('new').insert(0, 'New. '))
    await waitFor(() => expect(serverText()).toContain('New. '))
    await waitFor(() => expect(provider.hasUnsavedChanges).toBe(false))
    expect(serverText()).not.toContain('Offline only')
    expect(localStorage.getItem(mark)).not.toBeNull()

    // The next sync as an editor sends it; only then is the mark cleared.
    act(() => provider.reconnect())
    await waitFor(() => expect(serverText()).toContain('Offline only'))
    await waitFor(() => expect(localStorage.getItem(mark)).toBeNull())
    unmount()
  })
})
