import { screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { MsgType } from '../collab/protocol'
import { editorBox, setupEditor } from '../test/editorSetup'
import { BODY_FIELD } from './CollabEditor'

/** A row as a newer client would write it: content this build's schema does not know. */
function newerContent(kind: 'mark' | 'node'): Uint8Array {
  const doc = new Y.Doc()
  const body = doc.getXmlFragment(BODY_FIELD)
  const p = new Y.XmlElement('paragraph')
  const text = new Y.XmlText()
  text.insert(0, 'Commented by a newer app', kind === 'mark' ? { futureMark: { id: 'x1' } } : undefined)
  p.insert(0, [text])
  const nodes: (Y.XmlElement | Y.XmlText)[] = [p]
  if (kind === 'node') {
    const future = new Y.XmlElement('futureWidget')
    future.setAttribute('kind', 'chart')
    nodes.push(future)
  }
  body.insert(0, nodes)
  return Y.encodeStateAsUpdate(doc)
}

describe('content from a newer version of the app', () => {
  it.each(['mark', 'node'] as const)('an unknown %s stops syncing and leaves the shared document unchanged', async (kind) => {
    const t = setupEditor('owner')
    const row = newerContent(kind)
    t.server.log.push({ seq: 1, data: row })
    t.server.lastSeq = 1

    expect(await screen.findByText('This document was changed by a newer version of the app. Reload to continue.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reload' })).toBeInTheDocument()
    const box = await editorBox()
    await waitFor(() => expect(box).toHaveAttribute('contenteditable', 'false'))

    // Nothing was written back: no UPDATE frame, and the stored rows are exactly what the newer client wrote.
    expect(t.sockets.flatMap((s) => s.messages).filter((m) => m.type === MsgType.UPDATE)).toEqual([])
    expect(t.server.log).toEqual([{ seq: 1, data: row }])
    expect(t.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).toContain('Commented by a newer app')
  })

  it('never offers to reconnect once stopped for newer content', async () => {
    const t = setupEditor('owner')
    t.server.log.push({ seq: 1, data: newerContent('node') })
    t.server.lastSeq = 1

    await screen.findByText('This document was changed by a newer version of the app. Reload to continue.')
    await waitFor(() => expect(screen.getByTestId('sync-status')).toHaveTextContent('Offline'))
    expect(screen.queryByRole('button', { name: 'Retry now' })).not.toBeInTheDocument()
    expect(t.sockets).toHaveLength(1)
  })
})
