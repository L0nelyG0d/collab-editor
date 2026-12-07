import { screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { FakeApi } from '../test/fakeApi'
import { renderApp } from '../test/renderApp'

function signedIn() {
  const api = new FakeApi()
  api.addUser('amara', 'password123', true)
  api.addUser('tomas')
  return api
}

describe('trash', () => {
  it('is reached from the dashboard and lists only the caller’s trashed documents, newest first', async () => {
    const api = signedIn()
    api.addDoc('Live', 'amara')
    api.addTrashed('Older draft', 'amara', '2026-11-01T10:00:00Z')
    api.addTrashed('Newer draft', 'amara', '2026-11-20T10:00:00Z')
    api.addTrashed('Tomas’s draft', 'tomas')
    const { user } = renderApp(api.services())

    await user.click(await screen.findByRole('link', { name: 'Trash' }))
    expect(await screen.findByRole('heading', { name: 'Trash' })).toBeInTheDocument()
    expect(screen.getByText('Documents in the trash are deleted for good after 30 days.')).toBeInTheDocument()
    const titles = (await screen.findAllByRole('row')).slice(1).map((r) => within(r).getAllByRole('cell')[0].textContent)
    expect(titles).toEqual([expect.stringContaining('Newer draft'), expect.stringContaining('Older draft')])
    expect(screen.queryByText('Live')).not.toBeInTheDocument()
    expect(screen.queryByText('Tomas’s draft')).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Back to documents' })).toHaveAttribute('href', '/')
  })

  it('says when the trash is empty', async () => {
    renderApp(signedIn().services(), '/trash')
    expect(await screen.findByText('The trash is empty.')).toBeInTheDocument()
  })

  it('restores a document and announces it', async () => {
    const api = signedIn()
    const id = api.addTrashed('Old plan', 'amara')
    const { user } = renderApp(api.services(), '/trash')

    await user.click(await screen.findByRole('button', { name: 'Restore “Old plan”' }))
    expect(await screen.findByText('Restored “Old plan”. It is back in your documents.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Restore “Old plan”' })).not.toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Trash' })).toHaveFocus()
    expect(api.docs.get(id)?.trashedAt).toBeNull()
  })

  it('explains a restore of a document no longer in the trash', async () => {
    const api = signedIn()
    api.addTrashed('Old plan', 'amara')
    api.failNext('restoreDocument', 409, 'document is not in the trash')
    const { user } = renderApp(api.services(), '/trash')
    await user.click(await screen.findByRole('button', { name: 'Restore “Old plan”' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('That document is no longer in the trash.')
  })

  it('deletes forever only after confirming', async () => {
    const api = signedIn()
    const id = api.addTrashed('Old plan', 'amara')
    const { user } = renderApp(api.services(), '/trash')

    await user.click(await screen.findByRole('button', { name: 'Delete “Old plan” forever' }))
    expect(screen.getByText(/Delete this document for good\?/)).toHaveTextContent("can't be undone")
    expect(screen.getByRole('button', { name: 'Keep it' })).toHaveFocus()
    await user.click(screen.getByRole('button', { name: 'Keep it' }))
    expect(screen.getByRole('button', { name: 'Delete “Old plan” forever' })).toHaveFocus()
    expect(api.docs.has(id)).toBe(true)

    await user.click(screen.getByRole('button', { name: 'Delete “Old plan” forever' }))
    await user.click(screen.getByRole('button', { name: 'Delete forever' }))
    expect(await screen.findByText('Deleted “Old plan” for good.')).toBeInTheDocument()
    expect(api.docs.has(id)).toBe(false)
    expect(api.calls.find((c) => c.method === 'deleteDocument')?.args).toEqual([id, { permanent: true }])
  })

  it('offers a retry when the trash fails to load', async () => {
    const api = signedIn()
    api.addTrashed('Old plan', 'amara')
    api.failNext('listDocuments', 500)
    const { user } = renderApp(api.services(), '/trash')

    expect(await screen.findByRole('alert')).toHaveTextContent('The server ran into a problem.')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('button', { name: 'Restore “Old plan”' })).toBeInTheDocument()
  })
})
