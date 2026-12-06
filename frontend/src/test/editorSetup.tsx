import { screen } from '@testing-library/react'
import { afterEach } from 'vitest'
import * as Y from 'yjs'
import { inkFor } from '../collab/inks'
import { CollabProvider } from '../collab/provider'
import { BODY_FIELD } from '../editor/CollabEditor'
import { FakeApi } from './fakeApi'
import { FakeSyncServer, FakeWebSocket } from './fakeSync'
import { renderApp } from './renderApp'

const cleanups: (() => void)[] = []
afterEach(() => {
  cleanups.splice(0).forEach((f) => f())
})

/** A signed-in amara, one document, and a sync server for it. */
export function setupEditor(role: 'owner' | 'editor' | 'viewer' = 'owner', initialText?: string) {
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
export function remoteClient(server: FakeSyncServer, user: { id: number; name: string }) {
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


/** A Yjs document whose body is one paragraph per string, as a full update. */
export function bodyState(...paragraphs: string[]): Uint8Array {
  const doc = new Y.Doc()
  doc.getXmlFragment(BODY_FIELD).insert(
    0,
    paragraphs.map((text) => {
      const p = new Y.XmlElement('paragraph')
      p.insert(0, [new Y.XmlText(text)])
      return p
    }),
  )
  return Y.encodeStateAsUpdate(doc)
}

/** Plain text of the body in a Yjs document or update. */
export function bodyText(source: Y.Doc | Uint8Array): string {
  const doc = source instanceof Y.Doc ? source : new Y.Doc()
  if (!(source instanceof Y.Doc)) Y.applyUpdate(doc, source)
  return doc
    .getXmlFragment(BODY_FIELD)
    .toArray()
    .map((n) => (n instanceof Y.XmlElement ? n.toArray().map((t) => (t instanceof Y.XmlText ? t.toString() : '')).join('') : ''))
    .join('\n')
}

export const editorBox = (title = 'Launch plan') => screen.findByRole('textbox', { name: `Text of “${title}”` })
export const syncStatus = () => screen.getByTestId('sync-status')
