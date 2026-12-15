import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Peer } from '../collab/useCollab'
import { People } from './People'

const names = ['amara', 'bela', 'chen', 'dana', 'emil', 'farid']
const peers = (n: number): Peer[] => names.slice(0, n).map((name, i) => ({ id: i + 1, name, isSelf: i === 0 }))

// The narrow layout itself (three badges, then "+N", at 600 px and below) is CSS;
// e2e/tests/narrow-overflow.spec.ts measures it in a browser (#313).
describe('People: "+N" for narrow screens', () => {
  it('has no count for up to four people', () => {
    const { container } = render(<People peers={peers(4)} />)
    const list = screen.getByRole('list', { name: 'People in this document' })
    expect(list).not.toHaveClass('people--more')
    expect(container.querySelector('.people__more')).toBeNull()
    expect(within(list).getAllByRole('listitem')).toHaveLength(4)
  })

  it('counts everyone after the third, for the eye only', () => {
    const { container } = render(<People peers={peers(6)} />)
    const list = screen.getByRole('list', { name: 'People in this document' })
    expect(list).toHaveClass('people--more')

    const more = container.querySelector('.people__more')!
    expect(more).toHaveTextContent('+3')
    expect(more).toHaveAttribute('aria-hidden', 'true')
    expect(more).toHaveAttribute('title', 'dana, emil, farid')

    // Screen readers still hear all six names, and no "+3".
    const items = within(list).getAllByRole('listitem')
    expect(items.map((li) => li.textContent?.replace(/^[A-Z]{2}/, ''))).toEqual([
      'amara (you)',
      'bela',
      'chen',
      'dana',
      'emil',
      'farid',
    ])
  })
})
