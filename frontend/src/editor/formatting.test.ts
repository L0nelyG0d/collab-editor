import { describe, expect, it } from 'vitest'
import {
  alignStyle,
  FONT_FAMILIES,
  FONT_SIZES,
  fontFamilyStyle,
  fontSizeStyle,
  HIGHLIGHTS,
  highlightStyle,
  isAllowedHref,
  TEXT_COLORS,
  textColorStyle,
  validateLinkInput,
} from './formatting'

// Attribute values come from other clients through Yjs: only known ids become CSS.
const HOSTILE = ['url(http://evil.example/x)', 'red; background-image: url(//evil)', 'expression(alert(1))', 'var(--x)', '', null, 42, {}]

describe('style attributes are whitelisted', () => {
  it('font family: known ids map to a font stack, anything else to nothing', () => {
    for (const f of FONT_FAMILIES) expect(fontFamilyStyle(f.id)).toBe(`font-family: ${f.css}`)
    for (const v of HOSTILE) expect(fontFamilyStyle(v)).toBeNull()
  })

  it('font size: only preset sizes', () => {
    for (const s of FONT_SIZES) expect(fontSizeStyle(s)).toBe(`font-size: ${s}px`)
    for (const v of [...HOSTILE, 13, 999, '18', '18px', -1]) expect(fontSizeStyle(v)).toBeNull()
  })

  it('text colour and highlight: only palette ids', () => {
    for (const c of TEXT_COLORS) expect(textColorStyle(c.id)).toBe(`color: ${c.value}`)
    for (const h of HIGHLIGHTS) expect(highlightStyle(h.id)).toBe(`background-color: ${h.value}`)
    for (const v of [...HOSTILE, '#ff0000', 'crimson']) {
      expect(textColorStyle(v)).toBeNull()
      expect(highlightStyle(v)).toBeNull()
    }
  })

  it('alignment: left, center, right, justify only (left renders nothing)', () => {
    expect(alignStyle('left')).toBeNull()
    for (const a of ['center', 'right', 'justify']) expect(alignStyle(a)).toBe(`text-align: ${a}`)
    for (const v of [...HOSTILE, 'start', 'center; color: red']) expect(alignStyle(v)).toBeNull()
  })
})

describe('palettes meet 4.5:1 for document text', () => {
  const lum = (hex: string) => {
    const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const ratio = (a: string, b: string) => {
    const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x)
    return (hi + 0.05) / (lo + 0.05)
  }
  it.each(TEXT_COLORS.map((c) => [c.label, c.value]))('text colour %s on the page', (_l, value) => {
    expect(ratio(value, '#FFFFFF')).toBeGreaterThanOrEqual(4.5)
  })
  it.each(HIGHLIGHTS.map((h) => [h.label, h.value]))('ink text on highlight %s', (_l, value) => {
    expect(ratio('#16202E', value)).toBeGreaterThanOrEqual(4.5)
  })
})

describe('links', () => {
  it.each([
    ['https://example.com/a?b=1', 'https://example.com/a?b=1'],
    ['http://example.com', 'http://example.com/'],
    ['example.com/page', 'https://example.com/page'],
    ['  www.example.org  ', 'https://www.example.org/'],
    ['mailto:amara@example.com', 'mailto:amara@example.com'],
  ])('accepts %j as %j', (input, url) => {
    expect(validateLinkInput(input)).toEqual({ ok: true, url })
  })

  it.each([
    ['javascript:alert(1)'],
    ['JaVaScRiPt:alert(1)'],
    ['data:text/html,<b>x</b>'],
    ['ftp://example.com'],
    ['mailto:'],
    ['mailto:not-an-address'],
    [''],
    ['   '],
    ['/relative/path'],
    ['http://'],
    ['vbscript:msgbox(1)'],
  ])('rejects %j', (input) => {
    expect(validateLinkInput(input).ok).toBe(false)
  })

  it.each([
    ['https://example.com', true],
    ['http://example.com', true],
    ['mailto:a@b.co', true],
    ['javascript:alert(1)', false],
    [' javascript:alert(1)', false],
    ['data:text/html,x', false],
    ['//evil.example', false],
    ['', false],
  ])('isAllowedHref(%j) = %s (used when rendering links from peers)', (href, ok) => {
    expect(isAllowedHref(href)).toBe(ok)
  })
})
