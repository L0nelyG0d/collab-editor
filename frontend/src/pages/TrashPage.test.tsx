import { screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { fullTime } from '../lib/time'
import { FakeApi } from '../test/fakeApi'
import { renderApp } from '../test/renderApp'

// Each trash row formats its trash time with fullTime once per render: counting the calls counts row renders.
// `spy` keeps the real implementations.
vi.mock('../lib/time', { spy: true })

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

describe('trash paging (#179)', () => {
  it('shows the first 50 trashed documents and loads the rest on "Show more"', async () => {
    const api = signedIn()
    for (let i = 1; i <= 55; i++) api.addTrashed(`Draft ${i}`, 'amara', `2026-11-01T10:${String(59 - i).padStart(2, '0')}:00Z`)
    const { user } = renderApp(api.services(), '/trash')
    const rows = async () => (await screen.findAllByRole('row')).slice(1)
    expect(await rows()).toHaveLength(50)

    await user.click(screen.getByRole('button', { name: 'Show more' }))
    await waitFor(async () => expect(await rows()).toHaveLength(55))
    expect(screen.getByRole('button', { name: 'Restore “Draft 51”' })).toHaveFocus()
    expect(screen.queryByRole('button', { name: 'Show more' })).not.toBeInTheDocument()
    const titles = (await rows()).map((r) => within(r).getAllByRole('cell')[0].textContent)
    expect(titles).toEqual(Array.from({ length: 55 }, (_, i) => `Draft ${i + 1}`))
    const last = api.calls.filter((c) => c.method === 'listDocuments').at(-1)!.args[0]
    expect(last).toEqual({ trashed: true, cursor: expect.any(String) })
  })

  /** 51 trashed documents, "Draft 1" the most recently trashed. */
  function withTrashed() {
    const api = signedIn()
    for (let i = 1; i <= 51; i++) api.addTrashed(`Draft ${i}`, 'amara', `2026-11-01T10:${String(59 - i).padStart(2, '0')}:00Z`)
    return api
  }

  /**
   * Restores each shown document through the page. The button is looked up in its own row: a role query over
   * the whole page computes the role and name of every row's controls, 50 times over (#363, as #359).
   */
  async function restoreAllShown(user: ReturnType<typeof renderApp>['user']) {
    for (const row of (await screen.findAllByRole('row')).slice(1)) {
      const title = within(row).getAllByRole('cell')[0].textContent!
      await user.click(within(row).getByRole('button', { name: `Restore “${title}”` }))
      await screen.findByText(`Restored “${title}”. It is back in your documents.`)
    }
  }

  it('restores one document without drawing the other rows again (#363)', async () => {
    const api = signedIn()
    for (let i = 1; i <= 50; i++) api.addTrashed(`Draft ${i}`, 'amara', `2026-11-01T10:${String(59 - i).padStart(2, '0')}:00Z`)
    const { user } = renderApp(api.services(), '/trash')
    await screen.findByRole('button', { name: 'Restore “Draft 1”' })
    const row = (await screen.findAllByRole('row')).find((r) => within(r).queryByText('Draft 1', { exact: true }))!

    vi.mocked(fullTime).mockClear()
    await user.click(within(row).getByRole('button', { name: 'Restore “Draft 1”' }))
    await screen.findByText('Restored “Draft 1”. It is back in your documents.')

    expect((await screen.findAllByRole('row')).slice(1)).toHaveLength(49)
    // Only the row being restored is drawn again ("Restore" disabled while it waits); the other 49 are left as they are.
    // Drawing every row on each restore made emptying the trash cost seconds of CPU (#363, same as #359).
    expect(vi.mocked(fullTime).mock.calls.length).toBeLessThanOrEqual(2)
  })

  it('never says the trash is empty while more documents remain (#209)', async () => {
    const api = withTrashed()
    const { user } = renderApp(api.services(), '/trash')
    await restoreAllShown(user)

    expect(screen.queryByText('The trash is empty.')).not.toBeInTheDocument()
    // The next page takes the place of the removed rows; focus stays where the last removal put it.
    expect(await screen.findByRole('button', { name: 'Restore “Draft 51”' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Trash' })).toHaveFocus()
    expect(screen.getByText('Showing 1 more document.')).toBeInTheDocument()
    expect(screen.queryByText('The trash is empty.')).not.toBeInTheDocument()
  })

  it('moves focus to the first new row when more is loaded into an emptied trash (#209)', async () => {
    const api = withTrashed()
    const { user } = renderApp(api.services(), '/trash')
    await screen.findByRole('button', { name: 'Restore “Draft 1”' })
    api.failNext('listDocuments', 500)
    await restoreAllShown(user)

    expect(screen.queryByText('The trash is empty.')).not.toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent('The server ran into a problem.')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('button', { name: 'Restore “Draft 51”' })).toHaveFocus()
  })
})
