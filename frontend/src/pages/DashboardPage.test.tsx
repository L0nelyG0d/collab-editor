import { screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { FakeApi } from '../test/fakeApi'
import { renderApp } from '../test/renderApp'
import { sortNewestFirst } from './DashboardPage'

function signedIn() {
  const api = new FakeApi()
  api.addUser('amara', 'password123', true)
  api.addUser('tomas')
  return api
}

const rows = () => screen.getAllByRole('row').slice(1) // skip the header row
const rowFor = (title: string) => screen.getByRole('link', { name: title }).closest('tr')!

describe('dashboard', () => {
  it('lists documents newest first with owner, role and last edit', async () => {
    const api = signedIn()
    api.addDoc('Older plan', 'amara', {}, '2026-11-01T10:00:00Z')
    api.addDoc('Shared notes', 'tomas', { amara: 'editor' }, '2026-11-20T10:00:00Z')
    api.addDoc('Not mine', 'tomas', {}, '2026-11-25T10:00:00Z')
    renderApp(api.services())

    await screen.findByRole('link', { name: 'Shared notes' })
    expect(rows().map((r) => within(r).getByRole('link').textContent)).toEqual(['Shared notes', 'Older plan'])

    const shared = within(rowFor('Shared notes'))
    expect(shared.getByText('tomas')).toBeInTheDocument()
    expect(shared.getByText('Editor')).toBeInTheDocument()
    expect(shared.getByRole('link', { name: 'Shared notes' })).toHaveAttribute('href', expect.stringMatching(/^\/d\/doc-/))
    expect(within(rowFor('Older plan')).getByText('You')).toBeInTheDocument()
    expect(screen.queryByText('Not mine')).not.toBeInTheDocument()
  })

  it('invites the first action when the list is empty', async () => {
    const { user } = renderApp(signedIn().services())
    expect(await screen.findByText(/No documents yet/)).toBeInTheDocument()
    await user.click(screen.getAllByRole('button', { name: 'New document' })[1])
    expect(screen.getByLabelText('Title')).toHaveFocus()
  })

  it('offers a retry when the list fails to load', async () => {
    const api = signedIn()
    api.addDoc('Plan', 'amara')
    api.failNext('listDocuments', 500)
    const { user } = renderApp(api.services())

    expect(await screen.findByRole('alert')).toHaveTextContent('The server ran into a problem. Try again in a moment.')
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByRole('link', { name: 'Plan' })).toBeInTheDocument()
  })

  describe('create', () => {
    it('creates a document by keyboard and opens it', async () => {
      const api = signedIn()
      const { user } = renderApp(api.services())
      await screen.findByText(/No documents yet/)

      screen.getAllByRole('button', { name: 'New document' })[0].focus()
      await user.keyboard('{Enter}')
      await user.keyboard('  Quarterly plan  {Enter}')

      expect(await screen.findByRole('heading', { name: 'Quarterly plan' })).toBeInTheDocument()
      expect(api.calls.find((c) => c.method === 'createDocument')?.args).toEqual(['Quarterly plan'])
    })

    it('rejects a blank title without calling the server', async () => {
      const api = signedIn()
      const { user } = renderApp(api.services())
      await user.click((await screen.findAllByRole('button', { name: 'New document' }))[0])
      await user.click(screen.getByRole('button', { name: 'Create document' }))

      expect(screen.getByRole('alert')).toHaveTextContent('Give the document a title.')
      expect(screen.getByLabelText('Title')).toHaveFocus()
      expect(api.calls.some((c) => c.method === 'createDocument')).toBe(false)
    })

    it('shows a server error and keeps the form', async () => {
      const api = signedIn()
      api.failNext('createDocument', 0)
      const { user } = renderApp(api.services())
      await user.click((await screen.findAllByRole('button', { name: 'New document' }))[0])
      await user.type(screen.getByLabelText('Title'), 'Plan{Enter}')

      expect(await screen.findByRole('alert')).toHaveTextContent("Can't reach the server.")
      expect(screen.getByLabelText('Title')).toHaveValue('Plan')
    })

    it('cancels with Escape and returns focus to the button', async () => {
      const { user } = renderApp(signedIn().services())
      await user.click((await screen.findAllByRole('button', { name: 'New document' }))[0])
      await user.keyboard('{Escape}')

      expect(screen.queryByLabelText('Title')).not.toBeInTheDocument()
      expect(screen.getAllByRole('button', { name: 'New document' })[0]).toHaveFocus()
    })
  })

  describe('rename', () => {
    it('renames with Enter and moves the document to the top', async () => {
      const api = signedIn()
      api.addDoc('First', 'amara')
      api.addDoc('Second', 'amara')
      const { user } = renderApp(api.services())

      await user.click(await screen.findByRole('button', { name: 'Rename “First”' }))
      const input = screen.getByLabelText('New title')
      expect(input).toHaveFocus()
      await user.clear(input)
      await user.keyboard('Renamed{Enter}')

      expect(await screen.findByRole('link', { name: 'Renamed' })).toBeInTheDocument()
      expect(within(rows()[0]).getByRole('link').textContent).toBe('Renamed')
      expect(screen.getByRole('button', { name: 'Rename “Renamed”' })).toHaveFocus()
    })

    it('cancels with Escape and keeps the old title', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Rename “Plan”' }))
      await user.keyboard('xyz{Escape}')

      expect(screen.getByRole('link', { name: 'Plan' })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Rename “Plan”' })).toHaveFocus()
      expect(api.calls.some((c) => c.method === 'renameDocument')).toBe(false)
    })

    it.each([
      { name: 'a blank title', status: undefined, text: '   ', message: 'Give the document a title.' },
      {
        name: 'a lost permission (403)',
        status: 403,
        text: 'New',
        message: "You don't have permission to do that on this document. Ask its owner for access.",
      },
    ])('shows $name', async ({ status, text, message }) => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      if (status) api.failNext('renameDocument', status)
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Rename “Plan”' }))
      await user.clear(screen.getByLabelText('New title'))
      await user.type(screen.getByLabelText('New title'), `${text}{Enter}`)

      expect(await screen.findByRole('alert')).toHaveTextContent(message)
      expect(screen.getByLabelText('New title')).toBeInTheDocument()
    })
  })

  describe('move to trash', () => {
    it('asks first, then moves the document to the trash and announces it', async () => {
      const api = signedIn()
      const id = api.addDoc('Plan', 'amara')
      api.addDoc('Keep me', 'amara')
      const { user } = renderApp(api.services())

      await user.click(await screen.findByRole('button', { name: 'Move “Plan” to the trash' }))
      expect(screen.getByText(/Move this document to the trash\?/)).toHaveTextContent('deleted for good after 30 days')
      expect(screen.getByRole('button', { name: 'Keep it' })).toHaveFocus()
      await user.click(screen.getByRole('button', { name: 'Move to trash' }))

      expect(await screen.findByText('Moved “Plan” to the trash.')).toBeInTheDocument()
      expect(screen.queryByRole('link', { name: 'Plan' })).not.toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Keep me' })).toBeInTheDocument()
      expect(screen.getByRole('heading', { name: 'Documents' })).toHaveFocus()
      expect(api.docs.get(id)?.trashedAt).toBeTruthy()
      expect(api.calls.find((c) => c.method === 'deleteDocument')?.args).toEqual([id, {}])
    })

    it('keeps the document when the user changes their mind', async () => {
      const api = signedIn()
      const id = api.addDoc('Plan', 'amara')
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Move “Plan” to the trash' }))
      await user.click(screen.getByRole('button', { name: 'Keep it' }))

      expect(screen.getByRole('link', { name: 'Plan' })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Move “Plan” to the trash' })).toHaveFocus()
      expect(api.docs.get(id)?.trashedAt).toBeNull()
    })

    it('explains a failed move', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      api.failNext('deleteDocument', 404)
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Move “Plan” to the trash' }))
      await user.click(screen.getByRole('button', { name: 'Move to trash' }))

      expect(await screen.findByRole('alert')).toHaveTextContent('That document was deleted or is not shared with you.')
    })
  })

  describe('search', () => {
    const searchCalls = (api: FakeApi) => api.calls.filter((c) => c.method === 'listDocuments' && (c.args[0] as { q?: string })?.q)

    it('filters by title through the API once typing pauses', async () => {
      const api = signedIn()
      api.addDoc('Launch plan', 'amara')
      api.addDoc('Budget', 'amara')
      api.addDoc('Shared Plan', 'tomas', { amara: 'viewer' })
      const { user } = renderApp(api.services())
      await screen.findByRole('link', { name: 'Budget' })

      await user.type(screen.getByRole('searchbox', { name: 'Search documents' }), 'plan')
      await waitFor(() => expect(screen.queryByRole('link', { name: 'Budget' })).not.toBeInTheDocument())
      expect(rows().map((r) => within(r).getByRole('link').textContent)).toEqual(['Shared Plan', 'Launch plan'])
      // One request for the whole word, not one per letter.
      expect(searchCalls(api).map((c) => c.args)).toEqual([[{ q: 'plan' }]])
    })

    it('invites clearing a search that matches nothing', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      const { user } = renderApp(api.services())
      await screen.findByRole('link', { name: 'Plan' })

      const box = screen.getByRole('searchbox', { name: 'Search documents' })
      await user.type(box, 'zebra')
      expect(await screen.findByText('No documents match “zebra”.')).toBeInTheDocument()
      expect(screen.queryByText(/No documents yet/)).not.toBeInTheDocument()

      await user.click(screen.getByRole('button', { name: 'Clear search' }))
      expect(await screen.findByRole('link', { name: 'Plan' })).toBeInTheDocument()
      expect(box).toHaveValue('')
      expect(box).toHaveFocus()
    })

    it('explains a rejected search', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      const { user } = renderApp(api.services())
      await screen.findByRole('link', { name: 'Plan' })
      api.failNext('listDocuments', 400, 'search must be at most 100 characters')
      await user.type(screen.getByRole('searchbox', { name: 'Search documents' }), 'x')

      expect(await screen.findByRole('alert')).toHaveTextContent('Search must be at most 100 characters. Fix it and try again.')
    })
  })

  describe('make a copy', () => {
    it('copies a shared document and opens the copy', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'tomas', { amara: 'viewer' })
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Make a copy of “Plan”' }))

      expect(await screen.findByRole('heading', { name: 'Copy of Plan' })).toBeInTheDocument()
      const copy = [...api.docs.values()].find((d) => d.title === 'Copy of Plan')
      expect(copy?.owner).toBe('amara')
    })

    it('explains a failed copy', async () => {
      const api = signedIn()
      api.addDoc('Plan', 'amara')
      api.failNext('duplicateDocument', 500)
      const { user } = renderApp(api.services())
      await user.click(await screen.findByRole('button', { name: 'Make a copy of “Plan”' }))

      expect(await screen.findByRole('alert')).toHaveTextContent('The server ran into a problem.')
      expect(screen.getByRole('button', { name: 'Make a copy of “Plan”' })).toBeEnabled()
    })
  })

  it.each([
    { role: 'editor' as const, rename: true, del: false },
    { role: 'viewer' as const, rename: false, del: false },
  ])('shows an $role only the actions their role allows', async ({ role, rename, del }) => {
    const api = signedIn()
    api.addDoc('Shared', 'tomas', { amara: role })
    renderApp(api.services())
    await screen.findByRole('link', { name: 'Shared' })

    expect(!!screen.queryByRole('button', { name: 'Rename “Shared”' })).toBe(rename)
    expect(!!screen.queryByRole('button', { name: 'Move “Shared” to the trash' })).toBe(del)
    expect(screen.getByRole('button', { name: 'Make a copy of “Shared”' })).toBeInTheDocument()
  })
})

describe('sortNewestFirst', () => {
  const doc = (id: string, updatedAt: string) =>
    ({ id, title: id, owner: 'a', role: 'owner', linkRole: null, viaLink: false, createdAt: updatedAt, updatedAt, trashedAt: null }) as const

  it.each([
    ['fraction digits differ', ['2026-12-05T10:00:00.5Z', '2026-12-05T10:00:00.51Z'], ['1', '0']],
    ['offsets differ', ['2026-12-05T12:00:00+05:00', '2026-12-05T08:00:00Z'], ['1', '0']],
  ])('orders by instant when %s', (_name, stamps, order) => {
    const sorted = sortNewestFirst(stamps.map((s, i) => doc(String(i), s)))
    expect(sorted.map((d) => d.id)).toEqual(order)
  })
})
