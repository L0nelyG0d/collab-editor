import { act, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { applyAwarenessUpdate, Awareness, encodeAwarenessUpdate } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { People } from '../editor/People'
import { inkFor } from './inks'
import { usePeers } from './useCollab'

const cleanups: (() => void)[] = []
afterEach(() => cleanups.splice(0).forEach((f) => f()))

const ME = { id: 1, name: 'amara' }

function Harness({ awareness }: { awareness: Awareness }) {
  return <People peers={usePeers(awareness, ME)} />
}

/** A local awareness (me = amara, id 1) and a way to deliver states from other clients. */
function setup() {
  const local = new Awareness(new Y.Doc())
  local.setLocalStateField('user', { id: 1, name: 'amara', color: inkFor(1) })
  cleanups.push(() => local.destroy())
  const deliver = (state: Record<string, unknown>) => {
    const other = new Awareness(new Y.Doc())
    other.setLocalState(state)
    act(() => applyAwarenessUpdate(local, encodeAwarenessUpdate(other, [other.clientID]), 'remote'))
    other.destroy()
  }
  /** A remote update that claims to be from my own Yjs client id. */
  const deliverAsMyClientId = (state: Record<string, unknown>) => {
    const other = new Awareness(new Y.Doc())
    other.clientID = local.clientID
    other.doc.clientID = local.clientID
    // Make the remote clock newer than mine so applyAwarenessUpdate would accept it.
    for (let i = 0; i < 5; i++) other.setLocalState(state)
    act(() => applyAwarenessUpdate(local, encodeAwarenessUpdate(other, [other.clientID]), 'remote'))
    other.destroy()
  }
  render(<Harness awareness={local} />)
  const list = () => screen.getByRole('list', { name: 'People in this document' })
  const person = (name: string) => within(list()).getByText(name).closest('li')!
  return { local, deliver, deliverAsMyClientId, list, person }
}

describe('People and usePeers: remote awareness is untrusted', () => {
  it('derives a remote person’s ink from their id and never uses their colour string', () => {
    const { deliver, person } = setup()
    deliver({ user: { id: 2, name: 'tomas', color: 'url(http://attacker.example/leak)' } })
    const li = person('tomas')
    expect(li.style.getPropertyValue('--person-ink')).toBe(inkFor(2))
    expect(li.getAttribute('style')).not.toMatch(/url\(/)
  })

  it('keeps my own entry when another client claims my user id', () => {
    const { deliver, list } = setup()
    deliver({ user: { id: 1, name: 'mallory', color: '#000000' } })
    const items = within(list()).getAllByRole('listitem')
    expect(items).toHaveLength(1)
    expect(items[0]).toHaveTextContent('amara (you)')
    expect(list()).not.toHaveTextContent('mallory')
  })

  it('never lets a remote update for my client id replace my entry', () => {
    const { deliverAsMyClientId, list } = setup()
    deliverAsMyClientId({ user: { id: 1, name: 'mallory', color: '#000000' } })
    expect(within(list()).getAllByRole('listitem')[0]).toHaveTextContent('amara (you)')
    expect(list()).not.toHaveTextContent('mallory')
  })

  it('ignores remote states that are not a well-formed user', () => {
    const { deliver, list } = setup()
    const color = '#08775A' // a valid colour, so only the id and name decide
    for (const user of [{ id: '2', name: 'x' }, { id: 2.5, name: 'x' }, { id: -3, name: 'x' }, { id: 3 }, { id: 4, name: '' }, { id: 5, name: 'y'.repeat(200) }]) {
      deliver({ user: { ...user, color } })
    }
    expect(within(list()).getAllByRole('listitem')).toHaveLength(1)
  })

  it('lists a remote person once even with two tabs open', () => {
    const { deliver, list } = setup()
    deliver({ user: { id: 2, name: 'tomas', color: '#08775A' } })
    deliver({ user: { id: 2, name: 'tomas', color: '#08775A' } })
    expect(within(list()).getAllByText('tomas')).toHaveLength(1)
  })
})
