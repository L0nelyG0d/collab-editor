import { describe, expect, it } from 'vitest'
import { inkFor } from '../collab/inks'
import { caretMarks, renderCaret, renderSelection } from './carets'

// Remote awareness is written by other clients: its colour must never reach CSS.
const HOSTILE = [
  'url(http://attacker.example/leak)',
  'red; background-image: url(http://attacker.example/x)',
  'var(--x)',
  '#C2255C33',
  'expression(alert(1))',
]

describe('renderCaret', () => {
  it.each(HOSTILE)('ignores a remote colour (%s) and uses the ink derived from the user id', (color) => {
    const caret = renderCaret({ id: 2, name: 'tomas', color })
    expect(caret.style.getPropertyValue('--caret-ink')).toBe(inkFor(2))
    expect(caret.getAttribute('style') ?? '').not.toMatch(/url\(|var\(|expression/)
    expect(caret.dataset.ink).toBe(inkFor(2))
  })

  it('falls back to a neutral ink when the id is not a user id', () => {
    for (const id of ['2', 2.5, -1, undefined, Number.MAX_SAFE_INTEGER + 1]) {
      expect(renderCaret({ id, name: 'x', color: '#C2255C' }).style.getPropertyValue('--caret-ink')).toBe('#536072')
    }
  })

  it('shows the name as text, never as markup', () => {
    const caret = renderCaret({ id: 2, name: '<img src=x onerror=alert(1)>' })
    expect(caret.querySelector('img')).toBeNull()
    expect(caret.textContent).toBe('<img src=x onerror=alert(1)>')
  })
})

describe('renderSelection', () => {
  it.each(HOSTILE)('ignores a remote colour (%s)', (color) => {
    expect(renderSelection({ id: 3, color })).toEqual({
      style: `background-color: ${inkFor(3)}33`,
      class: 'collaboration-carets__selection',
    })
  })
})

describe('caretMarks', () => {
  function caret(attrs: Record<string, string>, top = 10): HTMLElement {
    const el = document.createElement('span')
    Object.assign(el.dataset, attrs)
    el.getBoundingClientRect = () => ({ top, height: 20, bottom: top + 20, left: 0, right: 0, width: 0, x: 0, y: top, toJSON() {} })
    return el
  }

  it('uses the ink derived from the user id, not a data attribute', () => {
    const marks = caretMarks([caret({ userId: '4', ink: 'url(http://attacker.example/m)' })], 1, 0)
    expect(marks).toEqual([{ key: 'u4', ink: inkFor(4), top: 10, height: 20 }])
  })

  it('skips carets without a valid user id', () => {
    expect(caretMarks([caret({ ink: '#C2255C' }), caret({ userId: 'abc' })], 1, 0)).toEqual([])
  })
})
