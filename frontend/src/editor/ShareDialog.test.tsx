import { screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { FakeApi } from '../test/fakeApi'
import { renderApp } from '../test/renderApp'

/** amara signed in; tomas and lena exist; one document. Sockets never open (not needed here). */
function setup(myRole: 'owner' | 'editor' | 'viewer') {
  const api = new FakeApi()
  api.addUser('amara', 'password123', true)
  api.addUser('tomas')
  api.addUser('lena')
  const docId =
    myRole === 'owner'
      ? api.addDoc('Launch plan', 'amara', { tomas: 'editor' })
      : api.addDoc('Launch plan', 'tomas', { amara: myRole, lena: 'viewer' })
  return { api, docId, ...renderApp(api.services(), `/d/${docId}`) }
}

const dialog = () => screen.getByRole('dialog', { name: 'Who has access to “Launch plan”' })
const rows = () => within(dialog()).getAllByRole('listitem')

describe('share dialog (owner)', () => {
  it('lists the owner first, then members with their roles', async () => {
    const { user } = setup('owner')
    await user.click(await screen.findByRole('button', { name: 'Share' }))
    expect(await within(dialog()).findByText('tomas')).toBeInTheDocument()
    expect(rows().map((r) => r.textContent)).toEqual([expect.stringMatching(/amara.*Owner/), expect.stringMatching(/tomas/)])
    expect(within(dialog()).getByLabelText('Role of tomas')).toHaveValue('editor')
    expect(within(dialog()).getByLabelText('Username')).toHaveFocus()
  })

  it('invites a person as a viewer', async () => {
    const { api, docId, user } = setup('owner')
    await user.click(await screen.findByRole('button', { name: 'Share' }))
    await within(dialog()).findByText('tomas')
    await user.type(within(dialog()).getByLabelText('Username'), 'lena')
    await user.selectOptions(within(dialog()).getByLabelText('Role'), 'viewer')
    await user.click(within(dialog()).getByRole('button', { name: 'Invite' }))

    expect(await within(dialog()).findByLabelText('Role of lena')).toHaveValue('viewer')
    expect(api.docs.get(docId)!.members.get('lena')).toBe('viewer')
    expect(within(dialog()).getByLabelText('Username')).toHaveValue('')
    expect(within(dialog()).getByRole('status')).toHaveTextContent('lena can now read this document.')
  })

  it.each([
    { name: 'an unknown account', username: 'zed', message: 'No account is called “zed”. Check the spelling.', calls: 1 },
    { name: 'an invalid username', username: 'Zed!', message: 'Use only lowercase letters, digits, "-" and "_" in the username.', calls: 0 },
    { name: 'the owner', username: 'amara', message: 'amara owns this document and already has full access.', calls: 0 },
  ])('explains $name', async ({ username, message, calls }) => {
    const { api, user } = setup('owner')
    await user.click(await screen.findByRole('button', { name: 'Share' }))
    await within(dialog()).findByText('tomas')
    await user.type(within(dialog()).getByLabelText('Username'), `${username}{Enter}`)
    expect(await within(dialog()).findByRole('alert')).toHaveTextContent(message)
    expect(api.calls.filter((c) => c.method === 'setMember')).toHaveLength(calls)
  })

  it('changes a role and removes a member', async () => {
    const { api, docId, user } = setup('owner')
    await user.click(await screen.findByRole('button', { name: 'Share' }))
    await user.selectOptions(await within(dialog()).findByLabelText('Role of tomas'), 'viewer')
    await waitFor(() => expect(api.docs.get(docId)!.members.get('tomas')).toBe('viewer'))
    expect(within(dialog()).getByRole('status')).toHaveTextContent('tomas can now read this document.')

    await user.click(within(dialog()).getByRole('button', { name: 'Remove tomas' }))
    await waitFor(() => expect(within(dialog()).queryByText('tomas')).not.toBeInTheDocument())
    expect(api.docs.get(docId)!.members.has('tomas')).toBe(false)
    expect(within(dialog()).getByRole('status')).toHaveTextContent('Removed tomas.')
  })

  it('shows a failed change and keeps the old role', async () => {
    const { api, user } = setup('owner')
    await user.click(await screen.findByRole('button', { name: 'Share' }))
    api.failNext('setMember', 0)
    await user.selectOptions(await within(dialog()).findByLabelText('Role of tomas'), 'viewer')
    expect(await within(dialog()).findByRole('alert')).toHaveTextContent("Can't reach the server.")
    expect(within(dialog()).getByLabelText('Role of tomas')).toHaveValue('editor')
  })

  it('closes with Escape and returns focus to the Share button', async () => {
    const { user } = setup('owner')
    const share = await screen.findByRole('button', { name: 'Share' })
    await user.click(share)
    await within(dialog()).findByText('tomas')
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(share).toHaveFocus()
  })
})

describe('share dialog (members)', () => {
  it.each(['editor', 'viewer'] as const)('a %s sees who has access but cannot change it', async (role) => {
    const { user } = setup(role)
    await user.click(await screen.findByRole('button', { name: 'People' }))
    await within(dialog()).findByText('lena')
    expect(within(dialog()).queryByLabelText('Username')).not.toBeInTheDocument()
    expect(within(dialog()).queryByRole('combobox')).not.toBeInTheDocument()
    expect(within(dialog()).queryByRole('button', { name: /Remove/ })).not.toBeInTheDocument()
    expect(rows()[0]).toHaveTextContent(/tomas.*Owner/)
  })

  it('a member can leave after confirming', async () => {
    const { api, docId, user } = setup('editor')
    await user.click(await screen.findByRole('button', { name: 'People' }))
    await user.click(await within(dialog()).findByRole('button', { name: 'Leave this document' }))
    expect(within(dialog()).getByRole('button', { name: 'Stay' })).toHaveFocus()
    await user.click(within(dialog()).getByRole('button', { name: 'Leave' }))

    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
    expect(screen.getByText('You left “Launch plan”.')).toBeInTheDocument()
    expect(api.docs.get(docId)!.members.has('amara')).toBe(false)
  })
})
