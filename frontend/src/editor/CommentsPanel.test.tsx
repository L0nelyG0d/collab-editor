import type { Editor } from '@tiptap/react'
import { act, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { addReply, COMMENTS_MAP, createThread, readThreads } from '../collab/comments'
import { editorBox, remoteClient, setupEditor, syncStatus } from '../test/editorSetup'
import { BODY_FIELD } from './CollabEditor'

const panel = () => screen.getByRole('complementary', { name: 'Comments' })

async function open(t: ReturnType<typeof setupEditor>) {
  const box = await editorBox()
  await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
  await t.user.click(screen.getByRole('button', { name: 'Comments' }))
  const editor = (box as unknown as { editor: Editor }).editor
  return { box, editor, panel: panel() }
}

describe('comments panel', () => {
  it('comments on the selected text; the thread and the mark reach the server', async () => {
    const t = setupEditor('owner', 'The banks are higher than the survey says.')
    const { editor, panel: p } = await open(t)
    act(() => {
      editor.commands.setTextSelection({ from: 5, to: 10 }) // "banks"
    })
    await t.user.click(within(p).getByRole('button', { name: 'Comment on selection' }))
    await t.user.type(within(p).getByLabelText('Comment'), 'Which survey?')
    await t.user.click(within(p).getByRole('button', { name: 'Post comment' }))

    const thread = await within(p).findByRole('article', { name: 'Comment on “banks”' })
    expect(thread).toHaveTextContent('Which survey?')
    expect(thread).toHaveTextContent('amara')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    const stored = t.server.storedDoc()
    const [only] = readThreads(stored)
    expect(only).toMatchObject({ quote: 'banks', comments: [{ text: 'Which survey?', author: { name: 'amara' } }] })
    expect(stored.getXmlFragment(BODY_FIELD).toString()).toContain(only.id)
  })

  it('asks for a selection first', async () => {
    const t = setupEditor('owner', 'Some text')
    const { panel: p } = await open(t)
    await t.user.click(within(p).getByRole('button', { name: 'Comment on selection' }))
    expect(within(p).getByRole('alert')).toHaveTextContent('Select some text in the document first, then choose Comment on selection.')
  })

  it('shows replies from others live and posts my reply', async () => {
    const t = setupEditor('owner', 'Hello world')
    const { panel: p } = await open(t)
    const remote = remoteClient(t.server, { id: t.tomas.id, name: 'tomas' })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    act(() => createThread(remote.doc, { id: 'th1', quote: 'world', author: { id: t.tomas.id, name: 'tomas' }, text: 'Too vague?', now: new Date().toISOString() }))
    const thread = await within(p).findByRole('article', { name: 'Comment on “world”' })

    act(() => addReply(remote.doc, 'th1', { author: { id: t.tomas.id, name: 'tomas' }, text: 'Or fine?', now: new Date().toISOString() }))
    await waitFor(() => expect(thread).toHaveTextContent('Or fine?'))

    await t.user.type(within(thread).getByLabelText('Reply'), 'It is fine.')
    await t.user.click(within(thread).getByRole('button', { name: 'Reply' }))
    await waitFor(() => expect(readThreads(remote.doc)[0].comments.map((c) => c.text)).toContain('It is fine.'))
  })

  it('resolves a thread and removes its highlight', async () => {
    const t = setupEditor('owner', 'The banks are higher.')
    const { editor, panel: p } = await open(t)
    act(() => {
      editor.commands.setTextSelection({ from: 5, to: 10 })
    })
    await t.user.click(within(p).getByRole('button', { name: 'Comment on selection' }))
    await t.user.type(within(p).getByLabelText('Comment'), 'Check this')
    await t.user.click(within(p).getByRole('button', { name: 'Post comment' }))
    const thread = await within(p).findByRole('article', { name: 'Comment on “banks”' })
    // The thread reaches the server once the coalescing window (#181) ends.
    const id = await waitFor(() => {
      const [stored] = readThreads(t.server.storedDoc())
      expect(stored).toBeDefined()
      return stored.id
    })

    await t.user.click(within(thread).getByRole('button', { name: 'Resolve' }))
    await waitFor(() => expect(readThreads(t.server.storedDoc())[0].resolved).toBe(true))
    await waitFor(() => expect(t.server.storedDoc().getXmlFragment(BODY_FIELD).toString()).not.toContain(id))
    expect(within(p).getByText(/1 resolved/)).toBeInTheDocument()
  })

  it('lets a viewer read threads but not comment, reply or resolve', async () => {
    const t = setupEditor('viewer', 'Hello world')
    const { panel: p } = await open(t)
    const remote = remoteClient(t.server, { id: t.tomas.id, name: 'tomas' })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    act(() => createThread(remote.doc, { id: 'th1', quote: 'world', author: { id: t.tomas.id, name: 'tomas' }, text: 'Visible', now: new Date().toISOString() }))
    const thread = await within(p).findByRole('article', { name: 'Comment on “world”' })
    expect(thread).toHaveTextContent('Visible')
    expect(within(p).queryByRole('button', { name: 'Comment on selection' })).not.toBeInTheDocument()
    expect(within(thread).queryByLabelText('Reply')).not.toBeInTheDocument()
    expect(within(thread).queryByRole('button', { name: 'Resolve' })).not.toBeInTheDocument()
    expect(t.server.storedDoc().getMap(COMMENTS_MAP).size).toBe(1)
  })

  it('does not say "No comments yet" when every thread is resolved', async () => {
    const t = setupEditor('owner', 'Hello world')
    const { panel: p } = await open(t)
    const remote = remoteClient(t.server, { id: t.tomas.id, name: 'tomas' })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    act(() => {
      createThread(remote.doc, { id: 'th1', quote: 'world', author: { id: t.tomas.id, name: 'tomas' }, text: 'Done', now: new Date().toISOString() })
      const thread = remote.doc.getMap(COMMENTS_MAP).get('th1') as import('yjs').Map<unknown>
      thread.set('resolved', true)
    })
    expect(await within(p).findByText('1 resolved')).toBeInTheDocument()
    expect(within(p).queryByText(/No comments yet/)).not.toBeInTheDocument()
    expect(within(p).getByText('No open comments.')).toBeInTheDocument()
  })

  it('shows at most 500 open threads and says how many there are', async () => {
    const t = setupEditor('viewer', 'Hello world')
    const { panel: p } = await open(t)
    const remote = remoteClient(t.server, { id: t.tomas.id, name: 'tomas' })
    await waitFor(() => expect(remote.provider.status).toBe('saved'))
    const start = Date.parse('2026-12-01T00:00:00Z')
    act(() => {
      remote.doc.transact(() => {
        for (let i = 0; i < 502; i++) {
          createThread(remote.doc, { id: `t${i}`, quote: 'q', author: { id: t.tomas.id, name: 'tomas' }, text: `n${i}`, now: new Date(start + i * 1000).toISOString() })
        }
      })
    })
    expect(await within(p).findByText('Showing the first 500 of 502 open threads.')).toBeInTheDocument()
    expect(within(p).getAllByRole('article')).toHaveLength(500)
  })

  it('moves focus to the new thread after posting, and explains an empty comment', async () => {
    const t = setupEditor('owner', 'The banks are higher.')
    const { editor, panel: p } = await open(t)
    act(() => {
      editor.commands.setTextSelection({ from: 5, to: 10 })
    })
    await t.user.click(within(p).getByRole('button', { name: 'Comment on selection' }))
    await t.user.click(within(p).getByRole('button', { name: 'Post comment' }))
    expect(within(p).getByRole('alert')).toHaveTextContent('Write a comment before posting.')

    await t.user.type(within(p).getByLabelText('Comment'), 'Source?')
    await t.user.click(within(p).getByRole('button', { name: 'Post comment' }))
    const thread = await within(p).findByRole('article', { name: 'Comment on “banks”' })
    await waitFor(() => expect(thread).toHaveFocus())
  })
})
