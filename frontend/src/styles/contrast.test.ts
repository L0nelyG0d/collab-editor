import { describe, expect, it } from 'vitest'
import { INKS } from '../collab/inks'
import sidePanelCss from '../editor/SidePanel.css?raw'
import global from './global.css?raw'

// DESIGN.md: text contrast at least 4.5:1. The values come from the stylesheets themselves.
const token = (name: string) => {
  const m = new RegExp(`--${name}:\\s*(#[0-9a-fA-F]{6})`).exec(global)
  if (!m) throw new Error(`token --${name} not found`)
  return m[1]
}

function luminance(hex: string): number {
  const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
  const [r, g, b] = c.map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

describe('text contrast (WCAG AA 4.5:1)', () => {
  const page = token('page')
  const desk = token('desk')
  it.each([
    ['ink on page', token('ink'), page],
    ['ink on desk', token('ink'), desk],
    ['ink-soft on page', token('ink-soft'), page],
    ['ink-soft on desk', token('ink-soft'), desk],
    ['blue on page', token('blue'), page],
    ['blue on desk', token('blue'), desk],
    ['white on blue', '#ffffff', token('blue')],
    ['danger on page', token('danger'), page],
    ['white on danger', '#ffffff', token('danger')],
    ...INKS.map((ink) => [`collaborator ink ${ink} on page`, ink, page] as [string, string, string]),
    ...INKS.map((ink) => [`white name label on ink ${ink}`, '#ffffff', ink] as [string, string, string]),
  ])('%s', (_name, fg, bg) => {
    expect(contrast(fg, bg)).toBeGreaterThanOrEqual(4.5)
  })

  it('inks are too light for the desk, so text in ink sits on the page colour (side panel included)', () => {
    expect(Math.min(...INKS.map((ink) => contrast(ink, desk)))).toBeLessThan(4.5)
    const sidePanel = /\.side-panel\s*\{[^}]*\}/.exec(sidePanelCss)?.[0] ?? ''
    expect(sidePanel).toMatch(/background:\s*var\(--page\)/)
  })
})
