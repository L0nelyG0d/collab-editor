import { act, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { inkFor } from '../collab/inks'
import { MsgType } from '../collab/protocol'
import { CollabProvider } from '../collab/provider'
import { BODY_FIELD } from '../editor/CollabEditor'
import { FakeApi } from '../test/fakeApi'
import { FakeSyncServer, FakeWebSocket } from '../test/fakeSync'
import { renderApp } from '../test/renderApp'

const cleanups: (() => void)[] = []
afterEach(() => {
  cleanups.splice(0).forEach((f) => f())
})

/** A signed-in amara, one document, and a sync server for it. */
function setup(role: 'owner' | 'editor' | 'viewer' = 'owner', initialText?: string) {
  const api = new FakeApi()
  const amara = api.addUser('amara', 'password123', true)
  const tomas = api.addUser('tomas')
  const docId = role === 'owner' ? api.addDoc('Launch plan', 'amara') : api.addDoc('Launch plan', 'tomas', { amara: role })
  const server = new FakeSyncServer({ autoFlush: true })
  if (initialText) {
    const seed = new Y.Doc()
    const p = new Y.XmlElement('paragraph')
    p.insert(0, [new Y.XmlText(initialText)])
    seed.getXmlFragment(BODY_FIELD).insert(0, [p])
    server.log.push({ seq: 1, data: Y.encodeStateAsUpdate(seed) })
    server.lastSeq = 1
  }
  const sockets: FakeWebSocket[] = []
  /** While down, new connections fail as if the server were unreachable. */
  const net = { down: false }
  // The server decides the connection's role from the API's current membership.
  const createSocket = (url: string) => {
    const ws = new FakeWebSocket(url)
    sockets.push(ws)
    const doc = api.docs.get(docId)
    const current = doc && (doc.owner === 'amara' ? 'owner' : doc.members.get('amara'))
    if (net.down) queueMicrotask(() => ws.fail())
    else if (current) server.accept(ws, current)
    else queueMicrotask(() => ws.fail())
    return ws
  }
  const utils = renderApp(api.services(createSocket), `/d/${docId}`)
  return { api, amara, tomas, docId, server, sockets, net, ...utils }
}

/** A second person in the same room, driven directly through a provider. */
function remoteClient(server: FakeSyncServer, user: { id: number; name: string }) {
  const doc = new Y.Doc()
  const provider = new CollabProvider({
    url: 'ws://test',
    doc,
    windowTarget: null,
    createSocket: (url) => {
      const ws = new FakeWebSocket(url)
      server.accept(ws, 'editor')
      return ws
    },
  })
  provider.awareness.setLocalStateField('user', { ...user, color: inkFor(user.id) })
  cleanups.push(() => provider.destroy())
  return { doc, provider }
}

const editorBox = () => screen.findByRole('textbox', { name: 'Text of “Launch plan”' })
const status = () => screen.getByTestId('sync-status')

describe('editor page', () => {
  it('loads the document, syncs and becomes editable', async () => {
    setup('owner', 'The draft goes out on Friday.')
    expect(await screen.findByRole('heading', { name: 'Launch plan' })).toBeInTheDocument()
    const box = await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(box).toHaveTextContent('The draft goes out on Friday.')
    expect(box).toHaveAttribute('contenteditable', 'true')
    expect(within(screen.getByRole('list', { name: 'People in this document' })).getByText('amara (you)')).toBeInTheDocument()
  })

  it('shows a collaborator’s edits, presence and caret in their ink', async () => {
    const { server, tomas } = setup('owner', 'Hello')
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    const remote = remoteClient(server, { id: tomas.id, name: tomas.username })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    act(() => {
      const frag = remote.doc.getXmlFragment(BODY_FIELD)
      const p = new Y.XmlElement('paragraph')
      p.insert(0, [new Y.XmlText('Second line from Tomas')])
      frag.insert(frag.length, [p])
      // Put Tomas's caret at the start of the document.
      const pos = Y.createRelativePositionFromTypeIndex(frag, 0)
      remote.provider.awareness.setLocalStateField('cursor', {
        anchor: Y.relativePositionToJSON(pos),
        head: Y.relativePositionToJSON(pos),
      })
    })

    const box = await editorBox()
    await waitFor(() => expect(box).toHaveTextContent('Second line from Tomas'))
    const people = screen.getByRole('list', { name: 'People in this document' })
    await waitFor(() => expect(within(people).getByText('tomas')).toBeInTheDocument())
    const caret = await waitFor(() => {
      const el = box.querySelector<HTMLElement>('.collaboration-carets__caret')
      expect(el).not.toBeNull()
      return el!
    })
    expect(caret).toHaveTextContent('tomas')
    expect(caret.style.getPropertyValue('--caret-ink')).toBe(inkFor(tomas.id))
  })

  it('never uses a collaborator’s published colour as CSS', async () => {
    const { server, tomas } = setup('owner', 'Hello')
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    const remote = remoteClient(server, { id: tomas.id, name: tomas.username })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    act(() => {
      remote.provider.awareness.setLocalStateField('user', { id: tomas.id, name: 'tomas', color: 'url(http://attacker.example/leak)' })
      const pos = Y.createRelativePositionFromTypeIndex(remote.doc.getXmlFragment(BODY_FIELD), 0)
      remote.provider.awareness.setLocalStateField('cursor', { anchor: Y.relativePositionToJSON(pos), head: Y.relativePositionToJSON(pos) })
    })
    const box = await editorBox()
    await waitFor(() => expect(box.querySelector('.collaboration-carets__caret')).not.toBeNull())
    const person = within(screen.getByRole('list', { name: 'People in this document' })).getByText('tomas').closest('li')!
    expect(person.style.getPropertyValue('--person-ink')).toBe(inkFor(tomas.id))
    const styled = [...document.querySelectorAll<HTMLElement>('[style]')].map((el) => el.getAttribute('style'))
    expect(styled.join(' ')).not.toMatch(/url\(/)
  })

  it('is read-only for a viewer and never sends edits', async () => {
    const { sockets } = setup('viewer', 'Read me')
    const box = await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(box).toHaveAttribute('contenteditable', 'false')
    expect(screen.getByText('You can read this document. Ask its owner if you need to edit it.')).toBeInTheDocument()
    expect(sockets[0].messages.some((m) => m.type === MsgType.UPDATE)).toBe(false)
  })

  it('shows offline when the connection drops and reconnects on Retry now', async () => {
    const { server, user, sockets } = setup('owner')
    await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    act(() => server.closeAll(1006))
    await waitFor(() => expect(status()).toHaveTextContent('Offline'))
    expect(await screen.findByText('Connection lost. Reconnecting.')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Retry now' }))
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(sockets).toHaveLength(2)
    expect(await screen.findByText('Back online.')).toBeInTheDocument()
  })

  it('keeps the document when the session ends with unsaved edits and saves them after an inline log in', async () => {
    const { api, server, user, net } = setup('owner')
    const box = await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    net.down = true
    act(() => server.closeAll(1006))
    await waitFor(() => expect(status()).toHaveTextContent('Offline'))
    await user.click(box)
    await user.keyboard('typed offline')

    api.expireSession()
    await act(async () => {
      await api.listDocuments().catch(() => undefined)
    })
    const banner = await screen.findByRole('form', { name: 'Log in again to save your changes' })
    expect(banner).toHaveTextContent('Your session has ended')
    expect(await editorBox()).toHaveTextContent('typed offline')

    net.down = false
    await user.type(within(banner).getByLabelText('Password'), 'password123{Enter}')

    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(screen.queryByRole('form', { name: 'Log in again to save your changes' })).not.toBeInTheDocument()
    expect(server.storedDoc().getXmlFragment(BODY_FIELD).toString()).toContain('typed offline')

    // A 401 from a request sent before the new log in must not bring the banner back.
    await act(async () => {
      await api.staleUnauthorized()
    })
    expect(screen.queryByRole('form', { name: 'Log in again to save your changes' })).not.toBeInTheDocument()
    expect(await editorBox()).toBeInTheDocument()
  })

  it('explains a failed inline log in and keeps the edits', async () => {
    const { api, server, user, net } = setup('owner')
    const box = await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    net.down = true
    act(() => server.closeAll(1006))
    await waitFor(() => expect(status()).toHaveTextContent('Offline'))
    await user.click(box)
    await user.keyboard('keep me')
    api.expireSession()
    await act(async () => {
      await api.listDocuments().catch(() => undefined)
    })
    const banner = await screen.findByRole('form', { name: 'Log in again to save your changes' })
    await user.type(within(banner).getByLabelText('Password'), 'wrong-password{Enter}')
    expect(await within(banner).findByRole('alert')).toHaveTextContent("That username and password don't match")
    expect(await editorBox()).toHaveTextContent('keep me')
  })

  it('signs out at once when the session ends and nothing is unsaved', async () => {
    const { api } = setup('owner')
    await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    api.expireSession()
    await act(async () => {
      await api.listDocuments().catch(() => undefined)
    })
    expect(await screen.findByText(/session has ended/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Log in again' })).not.toBeInTheDocument()
  })

  it('leaves for the dashboard when the document is deleted (4404)', async () => {
    const { server, api, docId } = setup('editor')
    await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    api.docs.delete(docId)
    act(() => server.closeAll(4404))

    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
    expect(screen.getByText('“Launch plan” was deleted by its owner.')).toBeInTheDocument()
  })

  it('switches to read-only when the role changes to viewer (4403)', async () => {
    const { server, api, docId, sockets } = setup('editor')
    const box = await editorBox()
    await waitFor(() => expect(box).toHaveAttribute('contenteditable', 'true'))

    api.docs.get(docId)!.members.set('amara', 'viewer')
    act(() => server.closeAll(4403))

    await waitFor(() => expect(box).toHaveAttribute('contenteditable', 'false'))
    expect(screen.getByText('You can read this document. Ask its owner if you need to edit it.')).toBeInTheDocument()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(sockets).toHaveLength(2)
  })

  it('leaves when access is removed (4403, then 404)', async () => {
    const { server, api, docId } = setup('editor')
    await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    api.docs.get(docId)!.members.delete('amara')
    act(() => server.closeAll(4403))

    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
    expect(screen.getByText('You no longer have access to “Launch plan”.')).toBeInTheDocument()
  })

  it('explains a change that is too large (1009) and retries on request', async () => {
    const { server, user } = setup('owner')
    await editorBox()
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))

    act(() => server.closeAll(1009))
    expect(await screen.findByRole('alert')).toHaveTextContent('Your last change is too large to save')
    expect(screen.queryByRole('button', { name: 'Retry now' })).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() => expect(status()).toHaveTextContent('Saved'))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('reports a document that cannot be opened', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'password123', true)
    renderApp(api.services(), '/d/missing')
    expect(await screen.findByRole('alert')).toHaveTextContent('That document no longer exists, or it was not shared with you.')
    expect(screen.getByRole('button', { name: 'Back to documents' })).toBeInTheDocument()
  })
})
