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

  it('saves the name that is in the field when Enter comes before the last keystroke has rendered (#111)', async () => {
    const t = setupEditor('owner', 'x')
    const p = await openPanel(t.user)
    const field = within(p).getByLabelText('Version name') as HTMLInputElement
    // The field holds text that React state has not caught up with yet.
    field.value = 'Typed fast'
    await t.user.click(within(p).getByRole('button', { name: 'Save version' }))

    await waitFor(() => expect(within(p).getByRole('status')).toHaveTextContent('Saved “Typed fast”.'), { timeout: 3000 })
    expect(t.api.calls.find((c) => c.method === 'saveVersion')!.args[1]).toBe('Typed fast')
  })

  it('clears an earlier success message when an error appears', async () => {
    const t = setupEditor('owner', 'x')
    const p = await openPanel(t.user)
    await t.user.type(within(p).getByLabelText('Version name'), 'First{Enter}')
    await waitFor(() => expect(within(p).getByRole('status')).toHaveTextContent('Saved “First”.'), { timeout: 3000 })
    t.api.failNext('saveVersion', 500)
    await t.user.type(within(p).getByLabelText('Version name'), 'Second{Enter}')
    expect(await within(p).findByRole('alert', {}, { timeout: 3000 })).toBeInTheDocument()
    expect(within(p).getByRole('status')).toHaveTextContent('')
  })

  describe('deleting a version', () => {
    const deleteButtons = (p: HTMLElement) => within(p).queryAllByRole('button', { name: /^Delete “/ }).map((b) => b.getAttribute('aria-label'))

    it('shows Delete on every row to the owner, as a quiet button next to Preview', async () => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Mine', 'amara', bodyState('a'))
      t.api.addVersion(t.docId, 'Theirs', 'tomas', bodyState('b'))
      const p = await openPanel(t.user)
      await within(p).findByRole('button', { name: 'Preview “Mine”' })
      expect(deleteButtons(p)).toEqual(['Delete “Theirs”', 'Delete “Mine”'])
      const del = within(p).getByRole('button', { name: 'Delete “Mine”' })
      expect(del).toHaveClass('button--quiet')
      expect(del).not.toHaveClass('button--primary')
      expect(del.previousElementSibling).toBe(within(p).getByRole('button', { name: 'Preview “Mine”' }))
    })

    it('shows an editor Delete only on their own versions', async () => {
      const t = setupEditor('editor', 'x')
      t.api.addVersion(t.docId, 'Mine', 'amara', bodyState('a'))
      t.api.addVersion(t.docId, 'Theirs', 'tomas', bodyState('b'))
      const p = await openPanel(t.user)
      await within(p).findByRole('button', { name: 'Preview “Theirs”' })
      expect(deleteButtons(p)).toEqual(['Delete “Mine”'])
    })

    it('shows a viewer no Delete at all (link viewers get the same derived role)', async () => {
      const t = setupEditor('viewer', 'x')
      t.api.addVersion(t.docId, 'Mine', 'amara', bodyState('a'))
      const p = await openPanel(t.user)
      await within(p).findByRole('button', { name: 'Preview “Mine”' })
      expect(deleteButtons(p)).toEqual([])

    })

    it.each([
      ['Cancel', async (t: ReturnType<typeof setupEditor>) => t.user.click(screen.getByRole('button', { name: 'Cancel' }))],
      ['Escape', async (t: ReturnType<typeof setupEditor>) => t.user.keyboard('{Escape}')],
    ])('asks first, and %s deletes nothing and returns focus', async (_name, dismiss) => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Draft', 'tomas', bodyState('a'))
      const p = await openPanel(t.user)
      const del = await within(p).findByRole('button', { name: 'Delete “Draft”' })
      await t.user.click(del)

      const dialog = await screen.findByRole('dialog', { name: 'Delete “Draft”? This cannot be undone.' })
      expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeInTheDocument()
      expect(within(dialog).getByRole('button', { name: 'Delete' })).toBeInTheDocument()
      // Focus must be inside the dialog before Escape is pressed.
      await waitFor(() => expect(dialog).toContainElement(document.activeElement as HTMLElement), { timeout: 3000 })
      await dismiss(t)

      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument(), { timeout: 3000 })
      expect(t.api.calls.some((c) => c.method === 'deleteVersion')).toBe(false)
      expect(within(p).getByText('Draft')).toBeInTheDocument()
      await waitFor(() => expect(del).toHaveFocus(), { timeout: 3000 })
    })

    it('deletes after confirming: one call, the row goes, the status says so', async () => {
      const t = setupEditor('owner', 'x')
      const id = t.api.addVersion(t.docId, 'Draft', 'tomas', bodyState('a'))
      t.api.addVersion(t.docId, 'Keep', 'tomas', bodyState('b'))
      const p = await openPanel(t.user)
      await t.user.click(await within(p).findByRole('button', { name: 'Delete “Draft”' }))
      await t.user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }))

      await waitFor(() => expect(within(p).queryByText('Draft')).not.toBeInTheDocument())
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(within(p).getByRole('status')).toHaveTextContent('Deleted “Draft”.')
      expect(within(p).getByText('Keep')).toBeInTheDocument()
      expect(t.api.calls.filter((c) => c.method === 'deleteVersion')).toEqual([{ method: 'deleteVersion', args: [t.docId, id] }])
      expect(t.api.calls.filter((c) => c.method === 'listVersions')).toHaveLength(1) // no reload
    })

    it('disables the confirming button while the request runs', async () => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Draft', 'tomas', bodyState('a'))
      const p = await openPanel(t.user)
      await t.user.click(await within(p).findByRole('button', { name: 'Delete “Draft”' }))
      let release = () => {}
      const real = t.api.deleteVersion.bind(t.api)
      t.api.deleteVersion = async (id, v) => {
        await new Promise<void>((r) => (release = r))
        return real(id, v)
      }
      await t.user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }))
      expect(await screen.findByRole('button', { name: 'Deleting…' })).toBeDisabled()
      release()
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    })

    it.each([
      { status: 403, message: 'You can no longer delete this version. Ask the document owner.', reloads: true },
      { status: 404, message: 'That version was already deleted.', reloads: true },
      { status: 500, message: 'The server ran into a problem. Try again in a moment.', reloads: false },
    ])('explains a $status, closes the dialog and keeps the panel working', async ({ status, message, reloads }) => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Draft', 'tomas', bodyState('a'))
      const p = await openPanel(t.user)
      await t.user.click(await within(p).findByRole('button', { name: 'Delete “Draft”' }))
      t.api.failNext('deleteVersion', status)
      await t.user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }))

      expect(await within(p).findByRole('alert')).toHaveTextContent(message)
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(t.api.calls.filter((c) => c.method === 'listVersions')).toHaveLength(reloads ? 2 : 1)
      // The server still has it (the fake only failed the call), so the row stays.
      expect(within(p).getByText('Draft')).toBeInTheDocument()
    })

    it('drops a row another person already deleted when the list reloads after a 404', async () => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Draft', 'tomas', bodyState('a'))
      t.api.addVersion(t.docId, 'Keep', 'tomas', bodyState('b'))
      const p = await openPanel(t.user)
      await t.user.click(await within(p).findByRole('button', { name: 'Delete “Draft”' }))
      t.api.docs.get(t.docId)!.versions = t.api.docs.get(t.docId)!.versions.filter((v) => v.name !== 'Draft')
      await t.user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }))

      expect(await within(p).findByRole('alert')).toHaveTextContent('That version was already deleted.')
      await waitFor(() => expect(within(p).queryByText('Draft')).not.toBeInTheDocument())
      expect(within(p).getByText('Keep')).toBeInTheDocument()
    })

    it('lets the panel save again after a delete made room at the limit', async () => {
      const t = setupEditor('owner', 'x')
      t.api.addVersion(t.docId, 'Old', 'tomas', bodyState('a'))
      const p = await openPanel(t.user)
      const limit = 'this document has reached the limit of 50 saved versions; delete a version or make a copy of it to save more'
      t.api.failNext('saveVersion', 422, limit)
      await t.user.type(within(p).getByLabelText('Version name'), 'New{Enter}')
      expect(await within(p).findByRole('alert', {}, { timeout: 3000 })).toHaveTextContent(/limit of 50 saved versions/)

      await t.user.click(within(p).getByRole('button', { name: 'Delete “Old”' }))
      await t.user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }))
      await waitFor(() => expect(within(p).queryByRole('alert')).not.toBeInTheDocument(), { timeout: 3000 })

      // The refused name is still in the field.
      await t.user.click(within(p).getByRole('button', { name: 'Save version' }))
      expect(await within(p).findByText('New', {}, { timeout: 3000 })).toBeInTheDocument()
      expect(within(p).queryByRole('alert')).not.toBeInTheDocument()
    })
  })
})
