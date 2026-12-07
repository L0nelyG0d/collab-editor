import { act, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MsgType } from '../collab/protocol'
import { bodyState, bodyText, editorBox, setupEditor, syncStatus } from '../test/editorSetup'

const panel = () => screen.getByRole('complementary', { name: 'Versions' })

async function openPanel(user: ReturnType<typeof setupEditor>['user']) {
  await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
  const toggle = screen.getByRole('button', { name: 'Versions' })
  await user.click(toggle)
  expect(toggle).toHaveAttribute('aria-expanded', 'true')
  return panel()
}

describe('versions panel', () => {
  it('lists saved versions newest first with author', async () => {
    const t = setupEditor('owner', 'Current text')
    t.api.addVersion(t.docId, 'First draft', 'tomas', bodyState('Old text'))
    t.api.addVersion(t.docId, 'Second draft', 'amara', bodyState('Newer text'))
    const p = await openPanel(t.user)
    const items = await within(p).findAllByRole('listitem')
    expect(items.map((i) => i.textContent)).toEqual([
      expect.stringMatching(/Second draft.*amara/),
      expect.stringMatching(/First draft.*tomas/),
    ])
  })

  it('saves the current document as a named version', async () => {
    const t = setupEditor('owner', 'The text to keep')
    const p = await openPanel(t.user)
    await t.user.type(within(p).getByLabelText('Version name'), 'Before the edit{Enter}')

    expect(await within(p).findByText('Before the edit')).toBeInTheDocument()
    const call = t.api.calls.find((c) => c.method === 'saveVersion')!
    expect(call.args[1]).toBe('Before the edit')
    expect(bodyText(call.args[2] as Uint8Array)).toBe('The text to keep')
    expect(within(p).getByLabelText('Version name')).toHaveValue('')
  })

  it.each([
    { name: 'a blank name', setupFail: undefined, text: '   ', message: 'Give the version a name.' },
    { name: 'a state over 8 MiB', setupFail: 413, text: 'Huge', message: 'This document is too large to save as a version (the limit is 8 MiB).' },
  ])('explains $name', async ({ setupFail, text, message }) => {
    const t = setupEditor('owner', 'x')
    const p = await openPanel(t.user)
    if (setupFail) t.api.failNext('saveVersion', setupFail)
    await t.user.type(within(p).getByLabelText('Version name'), `${text}{Enter}`)
    expect(await within(p).findByRole('alert')).toHaveTextContent(message)
  })

  it('previews a version read-only and goes back', async () => {
    const t = setupEditor('owner', 'Current text')
    t.api.addVersion(t.docId, 'First draft', 'tomas', bodyState('Old text', 'Second old line'))
    const p = await openPanel(t.user)
    await t.user.click(await within(p).findByRole('button', { name: 'Preview “First draft”' }))

    const preview = await screen.findByRole('textbox', { name: 'Preview of “First draft”' })
    await waitFor(() => expect(preview).toHaveTextContent('Old text'))
    expect(preview).toHaveAttribute('contenteditable', 'false')
    expect(screen.queryByRole('textbox', { name: 'Text of “Launch plan”' })).not.toBeInTheDocument()

    await t.user.click(screen.getByRole('button', { name: 'Back to the document' }))
    expect(await editorBox()).toHaveTextContent('Current text')
  })

  it('restores a version as a new edit that everyone receives', async () => {
    const t = setupEditor('owner', 'Current text')
    t.api.addVersion(t.docId, 'First draft', 'tomas', bodyState('Old text', 'Second old line'))
    const p = await openPanel(t.user)
    await t.user.click(await within(p).findByRole('button', { name: 'Preview “First draft”' }))
    await t.user.click(await screen.findByRole('button', { name: 'Restore this version' }))

    const box = await editorBox()
    await waitFor(() => expect(box).toHaveTextContent('Old text'))
    expect(box).not.toHaveTextContent('Current text')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(bodyText(t.server.storedDoc())).toBe('Old text\nSecond old line')
    expect(t.sockets[0].messages.some((m) => m.type === MsgType.UPDATE)).toBe(true)
    expect(await screen.findByText(/Restored “First draft”/)).toBeInTheDocument()
    // The text it replaced was kept as a version first.
    const kept = t.api.docs.get(t.docId)!.versions.find((v) => v.name === 'Before restoring “First draft”')
    expect(kept && bodyText(kept.state)).toBe('Current text')
  })

  it('shortens the name of the kept version so a long version name can still be restored', async () => {
    const t = setupEditor('owner', 'Current text')
    // 200 characters as the server counts them (code points), 400 UTF-16 units.
    const long = '😀'.repeat(200)
    t.api.addVersion(t.docId, long, 'tomas', bodyState('Old text'))
    const p = await openPanel(t.user)
    await t.user.click(await within(p).findByRole('button', { name: `Preview “${long}”` }))
    await t.user.click(await screen.findByRole('button', { name: 'Restore this version' }))

    await waitFor(() => expect(bodyText(t.server.storedDoc())).toBe('Old text'))
    const kept = t.api.docs.get(t.docId)!.versions.find((v) => v.name.startsWith('Before restoring “'))!
    expect([...kept.name]).toHaveLength(200)
    expect(kept.name).toBe(`Before restoring “${'😀'.repeat(180)}…”`)
    expect(bodyText(kept.state)).toBe('Current text')
  })

  it('lets a viewer list and preview but not save or restore', async () => {
    const t = setupEditor('viewer', 'Current text')
    t.api.addVersion(t.docId, 'First draft', 'tomas', bodyState('Old text'))
    const p = await openPanel(t.user)
    expect(within(p).queryByLabelText('Version name')).not.toBeInTheDocument()
    await t.user.click(await within(p).findByRole('button', { name: 'Preview “First draft”' }))
    await screen.findByRole('textbox', { name: 'Preview of “First draft”' })
    expect(screen.queryByRole('button', { name: 'Restore this version' })).not.toBeInTheDocument()
  })

  it('offers neither saving nor restoring while the document cannot be edited (sync stopped)', async () => {
    const t = setupEditor('owner', 'Current text')
    t.api.addVersion(t.docId, 'First draft', 'tomas', bodyState('Old text'))
    const p = await openPanel(t.user)
    expect(within(p).getByLabelText('Version name')).toBeInTheDocument()

    act(() => t.server.closeAll(1002))
    await waitFor(() => expect(within(p).queryByLabelText('Version name')).not.toBeInTheDocument())
    await t.user.click(await within(p).findByRole('button', { name: 'Preview “First draft”' }))
    await screen.findByRole('textbox', { name: 'Preview of “First draft”' })
    expect(screen.queryByRole('button', { name: 'Restore this version' })).not.toBeInTheDocument()
  })

  it.each([
    ['truncated bytes', [255, 255, 1, 2, 3, 99]],
    ['an unknown type reference', [7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7]],
  ])('explains a version that cannot be shown (%s) and keeps the app working', async (_name, bytes) => {
    const t = setupEditor('owner', 'Current text')
    t.api.addVersion(t.docId, 'Broken', 'tomas', new Uint8Array(bytes))
    const p = await openPanel(t.user)
    await t.user.click(await within(p).findByRole('button', { name: 'Preview “Broken”' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('This version cannot be shown.')
    expect(screen.queryByRole('button', { name: 'Restore this version' })).not.toBeInTheDocument()
    await t.user.click(screen.getByRole('button', { name: 'Back to the document' }))
    expect(await editorBox()).toHaveTextContent('Current text')
  })

  it('clears an earlier success message when an error appears', async () => {
    const t = setupEditor('owner', 'x')
    const p = await openPanel(t.user)
    await t.user.type(within(p).getByLabelText('Version name'), 'First{Enter}')
    await waitFor(() => expect(within(p).getByRole('status')).toHaveTextContent('Saved “First”.'))
    t.api.failNext('saveVersion', 500)
    await t.user.type(within(p).getByLabelText('Version name'), 'Second{Enter}')
    expect(await within(p).findByRole('alert')).toBeInTheDocument()
    expect(within(p).getByRole('status')).toHaveTextContent('')
  })
})
