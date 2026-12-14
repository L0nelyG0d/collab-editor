import type { Editor } from '@tiptap/react'
import { act, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { BODY_FIELD } from '../editor/CollabEditor'
import { editorBox, syncStatus } from '../test/editorSetup'
import { FakeApi } from '../test/fakeApi'
import { FakeSyncServer, FakeWebSocket } from '../test/fakeSync'
import type { LocalDocHandle, LocalDocStore } from '../collab/localStore'
import { MsgType } from '../collab/protocol'
import { MemoryDocStore } from '../test/memoryDocStore'
import { renderApp } from '../test/renderApp'

/**
 * One "device" (the same local store) used across several page loads, a
 * server that can go down, and an API that can be unreachable.
 */
function device() {
  // A fresh device: no offline profile or unsynced marks left by an earlier test.
  localStorage.clear()
  const api = new FakeApi()
  const me = api.addUser('amara', 'password123', true)
  api.addUser('tomas')
  const docId = api.addDoc('Field notes', 'amara', { tomas: 'editor' })
  const server = new FakeSyncServer({ autoFlush: true })
  const store = new MemoryDocStore()
  // Like the lazy IndexedDB store on a slow device: while held, a local copy
  // is applied only after release (and never once its page has gone).
  let held: Promise<void> | null = null
  let failLoads = false
  const failLocalLoads = () => {
    failLoads = true
  }
  const holdLoads = () => {
    let release = () => {}
    held = new Promise<void>((r) => (release = r))
    return () => {
      held = null
      release()
    }
  }
  const localStore: LocalDocStore = {
    open(userId, docId, doc): LocalDocHandle {
      let inner: LocalDocHandle | null = null
      let destroyed = false
      const failing = failLoads
      const whenLoaded = (held ?? Promise.resolve()).then(() => {
        if (failing) throw new Error('local copy could not be read')
        if (destroyed) return
        inner = store.open(userId, docId, doc)
        return inner.whenLoaded
      })
      return {
        whenLoaded,
        destroy() {
          destroyed = true
          inner?.destroy()
        },
      }
    },
    clear: (userId, docId) => store.clear(userId, docId),
    clearAll: () => store.clearAll(),
  }
  const net = { down: false }
  const createSocket = (url: string) => {
    const ws = new FakeWebSocket(url)
    if (net.down || api.offline) queueMicrotask(() => ws.fail())
    else server.accept(ws, 'owner')
    return ws
  }
  const load = (path = `/d/${docId}`) => renderApp(api.services(createSocket, localStore), path)
  const goOffline = () => {
    net.down = true
    api.offline = true
    act(() => server.closeAll(1006))
  }
  const goOnline = () => {
    net.down = false
    api.offline = false
    act(() => window.dispatchEvent(new Event('online')))
  }
  return { api, me, docId, server, store, load, goOffline, goOnline, holdLoads, failLocalLoads }
}

const unsyncedMarks = () => Object.keys(localStorage).filter((k) => k.startsWith('collab:unsynced:'))
const editorOf = async (title = 'Field notes') => ((await editorBox(title)) as unknown as { editor: Editor }).editor

describe('offline', () => {
  it('closes a draining editor on logout before clearing the local copy', async () => {
    const d = device()
    const opened = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    const socket = [...d.server.conns][0].ws
    const receive = socket.receive.bind(socket)
    socket.receive = (message) => {
      if (message instanceof Uint8Array || message.type !== MsgType.ACK) receive(message)
    }
    act(() => {
      ed.commands.insertContent('Waiting for an ACK')
      opened.unmount()
    })
    expect(socket.closedByClient).toBeNull()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    await user.click(await screen.findByRole('button', { name: 'Delete them and log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(socket.closedByClient).toEqual({ code: 1000 })
    expect(d.store.data.size).toBe(0)
  })

  it('reloads offline with the last state, keeps editing, and merges on reconnect', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Written online. ')
    })
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    first.unmount()

    // Reload with no network at all.
    d.goOffline()
    const second = d.load()
    const box = await editorBox('Field notes')
    await waitFor(() => expect(box).toHaveTextContent('Written online.'))
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Offline'))
    expect(box).toHaveAttribute('contenteditable', 'true')
    const ed2 = await editorOf()
    act(() => {
      ed2.commands.insertContent('Written offline.')
    })
    expect(syncStatus()).toHaveTextContent('Offline, changes not saved yet')
    second.unmount()

    // Another reload, still offline: the offline edit is still there.
    const third = d.load()
    await waitFor(async () => expect(await editorBox('Field notes')).toHaveTextContent('Written offline.'))

    // Back online: the edit reaches the server.
    d.goOnline()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(d.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).toContain('Written offline.')
    third.unmount()
  })

  it('marks an edit still in the coalescing window as unsynced until the server acks it (#181)', async () => {
    const d = device()
    d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(unsyncedMarks()).toEqual([])
    act(() => {
      ed.commands.insertContent('Just typed')
    })
    // Not sent yet (the window is 300 ms), but log out must already see it.
    expect(d.server.log).toHaveLength(0)
    expect(unsyncedMarks()).toHaveLength(1)
    expect(syncStatus()).not.toHaveTextContent('Saved')

    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(d.server.log).toHaveLength(1)
    expect(unsyncedMarks()).toEqual([])
  })

  it('clears local data and the offline profile on log out', async () => {
    const d = device()
    const { user } = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Private notes')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Private notes'))
    // Synced edits only: an edit still in the coalescing window (#181) would make log out ask first.
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))

    await user.click(screen.getByRole('button', { name: 'Log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(d.store.data.size).toBe(0)
    expect(Object.keys(localStorage).filter((k) => k.startsWith('collab:'))).toEqual([])
  })

  it('signs out on log out even when the server cannot be reached, and ends the server session once it is back (#90)', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Private notes')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Private notes'))
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))

    d.goOffline()
    await first.user.click(screen.getByRole('button', { name: 'Log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(screen.getByText(/You are logged out on this device\./)).toBeInTheDocument()
    expect(d.store.data.size).toBe(0)
    expect(Object.keys(localStorage).filter((k) => k.startsWith('collab:'))).toEqual(['collab:logout-pending'])
    expect(d.api.session).toBe('amara') // the server could not be told yet

    // A reload while still offline does not sign anyone in.
    first.unmount()
    d.load('/')
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()

    // Back online: the server session is ended, once.
    const before = d.api.calls.filter((c) => c.method === 'logout').length
    d.goOnline()
    await waitFor(() => expect(d.api.session).toBeNull())
    expect(d.api.calls.filter((c) => c.method === 'logout').length).toBe(before + 1)
    expect(Object.keys(localStorage).filter((k) => k.startsWith('collab:'))).toEqual([])
  })

  it('forgets the signed-in profile when the session ends, keeps the copies for the same user and clears them for another (#90)', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Kept notes')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Kept notes'))
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))

    d.api.expireSession()
    await act(() => d.api.staleUnauthorized())
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(localStorage.getItem('collab:me')).toBeNull()
    expect(d.store.textOf(d.me.id, d.docId)).toContain('Kept notes')

    // An offline reload no longer signs the previous person in.
    first.unmount()
    d.goOffline()
    const second = d.load('/')
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()

    // Another person logs in on this device: the first person's copies go.
    d.goOnline()
    await second.user.type(await screen.findByLabelText('Username'), 'tomas')
    await second.user.type(screen.getByLabelText('Password'), 'password123')
    await second.user.click(screen.getByRole('button', { name: 'Log in' }))
    await waitFor(() => expect(d.store.data.size).toBe(0))
    expect(Object.keys(localStorage).filter((k) => k.startsWith(`collab:doc:${d.me.id}:`))).toEqual([])
  })

  it('keeps unsynced offline edits on a failed log out unless the person confirms deleting them', async () => {
    const d = device()
    const { user } = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline only')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only'))
    expect(syncStatus()).toHaveTextContent('Offline, changes not saved yet')

    await user.click(screen.getByRole('button', { name: 'Log out' }))
    const warning = await screen.findByRole('alert')
    expect(warning).toHaveTextContent('Logging out would delete changes that are not saved to the server yet, in these documents:')
    expect(within(warning).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Field notes'])
    expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only')
    expect(await editorBox('Field notes')).toHaveTextContent('Offline only')

    await user.click(screen.getByRole('button', { name: 'Delete them and log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(d.store.data.size).toBe(0)
  })

  it.each([
    { name: 'online', online: true },
    { name: 'offline', online: false },
  ])('asks before log out deletes unsynced edits of a document that is closed ($name)', async ({ online }) => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline only')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only'))
    first.unmount()

    // A new page load on the dashboard: no editor is open.
    if (online) d.goOnline()
    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    const titles = await screen.findByRole('list', { name: 'Documents with unsaved changes' })
    expect(within(titles).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Field notes'])
    expect(screen.getByText(/not saved to the server yet/)).toBeInTheDocument()
    expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only')

    await user.click(screen.getByRole('button', { name: 'Delete them and log out' }))
    await waitFor(() => expect(d.store.data.size).toBe(0))
    if (online) expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
  })

  it('writes the unsynced mark again when another tab cleared it while edits are still unacked (#88)', async () => {
    const d = device()
    const { user } = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('First offline edit')
    })
    const key = `collab:unsynced:${d.me.id}:${d.docId}`
    await waitFor(() => expect(localStorage.getItem(key)).not.toBeNull())

    // Another tab that synced the document removes the shared mark.
    act(() => {
      localStorage.removeItem(key)
      window.dispatchEvent(new StorageEvent('storage', { key, oldValue: '1', newValue: null }))
    })
    expect(localStorage.getItem(key)).not.toBeNull()

    // A removal without a storage event here (as in the same window): the
    // next edit of this tab writes the mark again.
    localStorage.removeItem(key)
    act(() => {
      ed.commands.insertContent(' and a second one')
    })
    await waitFor(() => expect(localStorage.getItem(key)).not.toBeNull())

    // Log out still asks, and keeps the edits unless the person confirms.
    await user.click(screen.getByRole('button', { name: 'Log out' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('not saved to the server yet')
    expect(d.store.textOf(d.me.id, d.docId)).toContain('and a second one')
  })

  it('logs out without a question once the offline edits have reached the server', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline first')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline first'))
    first.unmount()

    d.goOnline()
    const second = d.load()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(d.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).toContain('Offline first')
    second.unmount()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(d.store.data.size).toBe(0)
  })

  it('keeps asking before log out when the page is left after the server sync but before the local copy loaded (#87)', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline only')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only'))
    first.unmount()

    // Back online on a slow device: the server sync finishes while the local
    // copy (with the offline edit) is still loading, and the page is left then.
    d.goOnline()
    const release = d.holdLoads()
    const second = d.load()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(d.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).not.toContain('Offline only')
    second.unmount()
    release()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    const titles = await screen.findByRole('list', { name: 'Documents with unsaved changes' })
    expect(within(titles).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Field notes'])
    expect(screen.getByText(/not saved to the server yet/)).toBeInTheDocument()
    expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only')
  })

  it('keeps asking before log out when the local copy could not be loaded', async () => {
    const d = device()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline only')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only'))
    first.unmount()

    d.goOnline()
    d.failLocalLoads()
    const second = d.load()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    second.unmount()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    const titles = await screen.findByRole('list', { name: 'Documents with unsaved changes' })
    expect(within(titles).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Field notes'])
    expect(screen.getByText(/not saved to the server yet/)).toBeInTheDocument()
    expect(d.store.textOf(d.me.id, d.docId)).toContain('Offline only')
  })

  it.each([
    { name: 'local copy loads after the server sync', hold: true },
    { name: 'local copy loads at once', hold: false },
  ])('keeps asking before log out when a document with offline edits is reopened read-only ($name) (#95)', async ({ hold }) => {
    const d = device()
    // amara edits tomas's document, so the owner can make her a viewer.
    const docId = d.api.addDoc('Shared notes', 'tomas', { amara: 'editor' })
    const first = d.load(`/d/${docId}`)
    const ed = await editorOf('Shared notes')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    d.goOffline()
    act(() => {
      ed.commands.insertContent('Offline only')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, docId)).toContain('Offline only'))
    first.unmount()

    // The owner makes amara a viewer. Back online, she opens the document
    // read-only: a viewer cannot send, so the offline edit stays on the device.
    d.api.docs.get(docId)!.members.set('amara', 'viewer')
    d.goOnline()
    const release = hold ? d.holdLoads() : () => {}
    const second = d.load(`/d/${docId}`)
    expect(await screen.findByText(/You can read this document/)).toBeInTheDocument()
    if (hold) {
      await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
      release()
    }
    await waitFor(async () => expect(await editorBox('Shared notes')).toHaveTextContent('Offline only'))
    expect(d.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).not.toContain('Offline only')
    expect(unsyncedMarks()).toEqual([`collab:unsynced:${d.me.id}:${docId}`])
    second.unmount()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    const titles = await screen.findByRole('list', { name: 'Documents with unsaved changes' })
    expect(within(titles).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Shared notes'])
    expect(d.store.textOf(d.me.id, docId)).toContain('Offline only')
  })

  it.each([
    { name: 'never finishes loading', fail: false },
    { name: 'fails to load', fail: true },
  ])('logs out without a question once online edits are saved although the local copy $name (#96)', async ({ fail }) => {
    const d = device()
    // Like y-indexeddb when IndexedDB cannot be opened: the load never settles, or it fails.
    if (fail) d.failLocalLoads()
    else d.holdLoads()
    const first = d.load()
    const ed = await editorOf()
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Online text')
    })
    expect(unsyncedMarks()).toEqual([`collab:unsynced:${d.me.id}:${d.docId}`])
    await waitFor(() => expect(d.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).toContain('Online text'))
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(unsyncedMarks()).toEqual([])
    first.unmount()

    const { user } = d.load('/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
  })

  it('clears the document’s local data when access is lost', async () => {
    const d = device()
    // amara is a member (not owner) of tomas's document here.
    const docId = d.api.addDoc('Shared notes', 'tomas', { amara: 'editor' })
    d.load(`/d/${docId}`)
    const ed = await editorOf('Shared notes')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    act(() => {
      ed.commands.insertContent('Draft')
    })
    await waitFor(() => expect(d.store.textOf(d.me.id, docId)).toContain('Draft'))

    d.api.docs.get(docId)!.members.delete('amara')
    act(() => d.server.closeAll(4403))
    expect(await screen.findByText('You no longer have access to “Shared notes”. Ask its owner to share it again.')).toBeInTheDocument()
    expect(d.store.data.has(`${d.me.id}:${docId}`)).toBe(false)
  })
})
