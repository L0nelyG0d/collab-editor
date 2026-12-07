import { screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { bodyState, editorBox, setupEditor, syncStatus } from '../test/editorSetup'

/** Captures what the page hands to the browser's download. */
function captureDownloads() {
  const files: { name: string; blob: Blob }[] = []
  const blobs = new Map<string, Blob>()
  vi.spyOn(URL, 'createObjectURL').mockImplementation((b) => {
    const url = `blob:test/${blobs.size}`
    blobs.set(url, b as Blob)
    return url
  })
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => undefined)
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
    files.push({ name: this.download, blob: blobs.get(this.href)! })
  })
  return files
}

const openFileMenu = async (user: ReturnType<typeof setupEditor>['user']) => {
  await user.click(screen.getByRole('button', { name: 'File' }))
  return screen.getByRole('group', { name: 'File' })
}

describe('editor file menu', () => {
  beforeEach(() => {
    // jsdom has no createObjectURL; the spies need something to replace.
    URL.createObjectURL ??= () => ''
    URL.revokeObjectURL ??= () => undefined
  })
  afterEach(() => vi.restoreAllMocks())

  it('opens and closes like a disclosure, returning focus on Escape', async () => {
    const { user } = setupEditor('owner', 'Hello')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    const button = screen.getByRole('button', { name: 'File' })
    expect(button).toHaveAttribute('aria-expanded', 'false')

    await openFileMenu(user)
    expect(button).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('button', { name: 'Make a copy' })).toHaveFocus()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('group', { name: 'File' })).not.toBeInTheDocument()
    expect(button).toHaveFocus()
  })

  it('makes a copy, even for a viewer, and opens it', async () => {
    const { user, api } = setupEditor('viewer', 'Hello')
    await waitFor(() => expect(syncStatus()).toHaveTextContent(/./))
    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Make a copy' }))

    expect(await screen.findByRole('heading', { name: 'Copy of Launch plan' })).toBeInTheDocument()
    expect([...api.docs.values()].find((d) => d.title === 'Copy of Launch plan')?.owner).toBe('amara')
  })

  it('opens the copy fresh, without the preview, panel or Restore of the original', async () => {
    const { user, api, docId } = setupEditor('owner', 'Hello')
    api.addVersion(docId, 'Draft 1', 'tomas', bodyState('Old text'))
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    await user.click(screen.getByRole('button', { name: 'Versions' }))
    const p = screen.getByRole('complementary', { name: 'Versions' })
    await user.click(await within(p).findByRole('button', { name: 'Preview “Draft 1”' }))
    await screen.findByRole('button', { name: 'Restore this version' })

    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Make a copy' }))

    expect(await screen.findByRole('heading', { name: 'Copy of Launch plan' })).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Preview of “Draft 1”' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Restore this version' })).not.toBeInTheDocument()
    expect(screen.queryByRole('complementary', { name: 'Versions' })).not.toBeInTheDocument()
  })

  it('explains a failed copy', async () => {
    const { user, api } = setupEditor('owner', 'Hello')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    api.failNext('duplicateDocument', 0)
    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Make a copy' }))

    expect(await screen.findByRole('alert')).toHaveTextContent("No copy was made. Can't reach the server.")
  })

  it('downloads the text as Markdown and as HTML, escaped', async () => {
    const files = captureDownloads()
    const { user } = setupEditor('owner', 'Use <b> & *stars*')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    expect(await editorBox()).toHaveTextContent('Use <b> & *stars*')

    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Download as Markdown (.md)' }))
    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Download as HTML (.html)' }))

    expect(files.map((f) => f.name)).toEqual(['Launch plan.md', 'Launch plan.html'])
    expect(await files[0].blob.text()).toBe('Use \\<b\\> & \\*stars\\*\n')
    expect(files[0].blob.type).toBe('text/markdown;charset=utf-8')
    const html = await files[1].blob.text()
    expect(html).toContain('<title>Launch plan</title>')
    expect(html).toContain('<p>Use &lt;b&gt; &amp; *stars*</p>')
    expect(screen.queryByRole('group', { name: 'File' })).not.toBeInTheDocument()
  })

  it('prints through the browser', async () => {
    const print = vi.fn()
    vi.stubGlobal('print', print)
    const { user } = setupEditor('owner', 'Hello')
    await waitFor(() => expect(syncStatus()).toHaveTextContent('Saved'))
    await openFileMenu(user)
    await user.click(screen.getByRole('button', { name: 'Print' }))
    expect(print).toHaveBeenCalledTimes(1)
    vi.unstubAllGlobals()
  })
})
