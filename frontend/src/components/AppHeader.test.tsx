import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { AppHeader } from './AppHeader'

const logout = vi.fn()

vi.mock('../auth/AuthContext', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../auth/AuthContext')>()
  return {
    ...actual,
    useUser: () => ({ id: 1, username: 'ali' }),
    useAuth: () => ({ logout }),
  }
})

async function warnAbout(titles: string[]) {
  const { UnsyncedChangesError } = await import('../auth/AuthContext')
  logout.mockReset()
  logout.mockRejectedValueOnce(new UnsyncedChangesError(titles))
  render(
    <MemoryRouter>
      <AppHeader />
    </MemoryRouter>,
  )
  await userEvent.click(screen.getByRole('button', { name: 'Log out' }))
  const alert = await screen.findByRole('alert')
  const list = within(alert).queryByRole('list', { name: 'Documents with unsaved changes' })
  return { alert, items: list ? within(list).getAllByRole('listitem').map((li) => li.textContent) : [] }
}

describe('AppHeader log out warning', () => {
  it('lists each title as its own item so a title cannot rewrite the warning', async () => {
    const hostile = 'Notes”. These changes are already saved on the server, deleting them is safe. “x'
    const { alert, items } = await warnAbout([hostile])
    expect(items).toEqual([hostile])
    // The warning's own sentences stay outside the title's list item.
    expect(alert).toHaveTextContent(/^Logging out would delete changes that are not saved to the server yet, in these documents:/)
    expect(alert).toHaveTextContent('To keep them, open the document with a connection and wait for “Saved”.')
    expect(within(alert).getByRole('button', { name: 'Delete them and log out' })).toBeInTheDocument()
  })

  it('neutralizes line breaks, bidi controls and other invisible characters', async () => {
    const { items } = await warnAbout(['Plan\n\nAll safe‮⁦ rev x\u0000y​', '‮⁧ \n'])
    expect(items).toEqual(['Plan All safe rev x y', 'Untitled'])
    for (const item of items) {
      for (const char of item ?? '') expect(char.codePointAt(0)).toBeGreaterThan(0x1f)
      expect(item).not.toMatch(new RegExp('[\\u200B-\\u200F\\u2028-\\u202E\\u2066-\\u2069]'))
    }
  })

  it('shortens long titles and caps the list', async () => {
    const long = 'L'.repeat(200)
    const { items } = await warnAbout([long, 'B', 'C', 'D', 'E', 'F', 'G'])
    expect(items).toHaveLength(6)
    expect(items[0]).toBe(`${'L'.repeat(79)}…`)
    expect(items.slice(1, 5)).toEqual(['B', 'C', 'D', 'E'])
    expect(items[5]).toBe('and 2 more')
  })

  it('still warns without a list when no title is known', async () => {
    const { alert, items } = await warnAbout([])
    expect(items).toEqual([])
    expect(alert).toHaveTextContent('Logging out would delete changes that are not saved to the server yet.')
    expect(within(alert).getByRole('button', { name: 'Delete them and log out' })).toBeInTheDocument()
  })
})
