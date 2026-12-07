import type { Editor } from '@tiptap/react'
import { act, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { editorBox, setupEditor, syncStatus } from '../test/editorSetup'
import { BODY_FIELD } from './CollabEditor'

const toolbar = () => screen.getByRole('toolbar', { name: 'Formatting' })

async function ready(role: 'owner' | 'editor' | 'viewer' = 'owner', text = 'Hello world') {
  const t = setupEditor(role, text)
  const box = await editorBox()
  await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
  const editor = (box as unknown as { editor: Editor }).editor
  // The toolbar is enabled once the editor is (a moment after "Saved" first shows).
  if (role !== 'viewer') await waitFor(() => expect(within(toolbar()).getByLabelText('Font')).toBeEnabled())
  // Opening a document focuses its text one frame later; let that land first.
  if (role !== 'viewer') await waitFor(() => expect(box).toHaveFocus())
  return { ...t, box, editor }
}

const stored = (t: Awaited<ReturnType<typeof ready>>) => t.server.storedDoc().getXmlFragment(BODY_FIELD).toString()
const selectAll = (editor: Editor) =>
  act(() => {
    editor.commands.selectAll()
  })

describe('formatting toolbar', () => {
  it('is shown to editors and not to viewers', async () => {
    await ready('editor')
    expect(toolbar()).toBeInTheDocument()
  })

  it('is not shown to viewers', async () => {
    await ready('viewer')
    expect(screen.queryByRole('toolbar', { name: 'Formatting' })).not.toBeInTheDocument()
  })

  it('has one tab stop and moves with the arrow keys (roving tabindex)', async () => {
    const t = await ready()
    const controls = () => [...toolbar().querySelectorAll<HTMLElement>('button, select')]
    const stops = () => controls().filter((c) => c.tabIndex === 0)
    expect(stops()).toHaveLength(1)
    const firstLabel = stops()[0].getAttribute('aria-label')
    act(() => stops()[0].focus())
    await t.user.keyboard('{ArrowRight}')
    expect(stops()).toHaveLength(1)
    expect(stops()[0]).toBe(document.activeElement)
    expect(stops()[0].getAttribute('aria-label')).not.toBe(firstLabel)
    await t.user.keyboard('{End}')
    expect(document.activeElement?.getAttribute('aria-label')).toBe('Keyboard shortcuts')
    await t.user.keyboard('{Home}')
    expect(document.activeElement?.getAttribute('aria-label')).toBe(firstLabel)
    expect(stops()).toEqual([document.activeElement])
  })

  it('bolds the selection and shows the button pressed', async () => {
    const t = await ready()
    selectAll(t.editor)
    const bold = within(toolbar()).getByRole('button', { name: 'Bold' })
    await t.user.click(bold)
    expect(bold).toHaveAttribute('aria-pressed', 'true')
    await waitFor(() => expect(stored(t)).toContain('<bold>'))
  })

  it.each([
    ['Font', 'georgia', 'fontFamily'],
    ['Font size', '24', 'fontSize'],
    ['Text colour', 'blue', 'color'],
    ['Highlight', 'yellow', 'highlight'],
  ])('%s applies a whitelisted value', async (label, value, attr) => {
    const t = await ready()
    selectAll(t.editor)
    await t.user.selectOptions(within(toolbar()).getByLabelText(label), value)
    await waitFor(() => expect(t.editor.getAttributes('textStyle')[attr]).toBe(attr === 'fontSize' ? 24 : value))
    await waitFor(() => expect(stored(t)).toContain('textStyle'))
  })

  it('turns a paragraph into a heading, centres it and makes a checklist', async () => {
    const t = await ready()
    await t.user.selectOptions(within(toolbar()).getByLabelText('Text style'), 'h1')
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Align centre' }))
    await waitFor(() => expect(stored(t)).toMatch(/<heading[^>]*level="1"/))
    expect(stored(t)).toContain('textAlign="center"')
    await t.user.selectOptions(within(toolbar()).getByLabelText('Text style'), 'p')
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Checklist' }))
    await waitFor(() => expect(stored(t)).toMatch(/<tasklist>/i))
  })

  it('inserts only safe links', async () => {
    const t = await ready()
    act(() => {
      t.editor.commands.setTextSelection({ from: 1, to: 6 }) // "Hello"
    })
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Insert link' }))
    const dialog = screen.getByRole('dialog', { name: 'Insert link' })
    await t.user.type(within(dialog).getByLabelText('Web address'), 'javascript:alert(1){Enter}')
    expect(within(dialog).getByRole('alert')).toHaveTextContent('Use a web address (https://…) or an email address (mailto:…).')
    await t.user.clear(within(dialog).getByLabelText('Web address'))
    await t.user.type(within(dialog).getByLabelText('Web address'), 'example.com{Enter}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(stored(t)).toContain('https://example.com/'))
  })

  it('never changes a locked document through the link dialog', async () => {
    const t = await ready()
    act(() => {
      t.editor.commands.setTextSelection({ from: 1, to: 6 }) // "Hello"
    })
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Insert link' }))
    const dialog = screen.getByRole('dialog', { name: 'Insert link' })

    // The editor locks while the dialog is open (here: the sync stopped).
    act(() => t.server.closeAll(1002))
    await waitFor(() => expect(t.box).toHaveAttribute('contenteditable', 'false'))
    expect(screen.queryByRole('dialog', { name: 'Insert link' })).not.toBeInTheDocument()
    expect(dialog).not.toBeInTheDocument()
    expect(t.editor.getHTML()).not.toContain('<a ')

    // Mod-K does not open it while locked either.
    act(() => {
      t.box.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, metaKey: true, bubbles: true }))
    })
    expect(screen.queryByRole('dialog', { name: 'Insert link' })).not.toBeInTheDocument()
  })

  it('undoes and redoes through the shared undo history', async () => {
    const t = await ready()
    act(() => {
      t.editor.chain().focus('end').insertContent(' again').run()
    })
    await waitFor(() => expect(t.box).toHaveTextContent('Hello world again'))
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Undo' }))
    await waitFor(() => expect(t.box).toHaveTextContent(/^Hello world$/))
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Redo' }))
    await waitFor(() => expect(t.box).toHaveTextContent('Hello world again'))
  })

  it('clears formatting', async () => {
    const t = await ready()
    selectAll(t.editor)
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Bold' }))
    await t.user.selectOptions(within(toolbar()).getByLabelText('Text colour'), 'blue')
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Clear formatting' }))
    await waitFor(() => expect(stored(t)).not.toMatch(/<bold>|textStyle/))
  })

  it('counts words and characters', async () => {
    const t = await ready('owner', 'Hello wide world')
    expect(screen.getByText('3 words, 16 characters')).toBeInTheDocument()
    act(() => {
      t.editor.chain().focus('end').insertContent(' again').run()
    })
    expect(await screen.findByText('4 words, 22 characters')).toBeInTheDocument()
  })

  it('opens the keyboard shortcuts from the toolbar and with Ctrl+/', async () => {
    const t = await ready()
    await t.user.click(within(toolbar()).getByRole('button', { name: 'Keyboard shortcuts' }))
    const dialog = screen.getByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(within(dialog).getByText('Bold')).toBeInTheDocument()
    await t.user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    act(() => {
      t.editor.commands.focus()
    })
    await t.user.keyboard('{Control>}/{/Control}')
    expect(await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })).toBeInTheDocument()
  })
})
