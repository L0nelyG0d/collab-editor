import { describe, expect, it } from 'vitest'
import { INKS, inkFor, isAwarenessUser } from '../collab/inks'
import { layoutTicks } from './Margin'
import { statusText } from './SyncStatusLine'

describe('layoutTicks', () => {
  it.each([
    { name: 'no marks', marks: [], expected: [] },
    {
      name: 'separate lines keep their own top and slot 0',
      marks: [
        { key: 'b', ink: '#2', top: 60, height: 30 },
        { key: 'a', ink: '#1', top: 0, height: 30 },
      ],
      expected: [
        { key: 'a', top: 0, slot: 0 },
        { key: 'b', top: 60, slot: 0 },
      ],
    },
    {
      name: 'two people on one line sit side by side',
      marks: [
        { key: 'a', ink: '#1', top: 30, height: 30 },
        { key: 'b', ink: '#2', top: 32, height: 30 },
      ],
      expected: [
        { key: 'a', top: 30, slot: 0 },
        { key: 'b', top: 30, slot: 1 },
      ],
    },
  ])('$name', ({ marks, expected }) => {
    expect(layoutTicks(marks).map(({ key, top, slot }) => ({ key, top, slot }))).toEqual(expected)
  })
})

describe('statusText', () => {
  it.each([
    [{ status: 'saved', unsaved: false }, 'Saved'],
    [{ status: 'syncing', unsaved: true }, 'Syncing…'],
    [{ status: 'offline', unsaved: false }, 'Offline'],
    [{ status: 'offline', unsaved: true }, 'Offline, changes not saved yet'],
    [{ status: 'syncing', unsaved: true, readOnly: true }, 'Not saved: read-only'],
    [{ status: 'offline', unsaved: true, readOnly: true }, 'Not saved: read-only'],
    [{ status: 'saved', unsaved: false, readOnly: true }, 'Saved'],
  ] as const)('%j -> %s', (state, text) => {
    expect(statusText(state)).toBe(text)
  })
})

describe('inkFor', () => {
  it('gives each person one stable ink from the palette', () => {
    expect(inkFor(7)).toBe(inkFor(7))
    expect(new Set([1, 2, 3, 4, 5].map(inkFor)).size).toBe(INKS.length)
    expect(INKS).toContain(inkFor(-3))
  })

  it.each([
    [{ id: 1, name: 'a', color: '#C2255C' }, true],
    [{ id: '1', name: 'a', color: '#C2255C' }, false],
    [{ name: 'a', color: '#C2255C' }, false],
    [null, false],
  ])('isAwarenessUser(%j) = %s', (u, ok) => {
    expect(isAwarenessUser(u)).toBe(ok)
  })
})
