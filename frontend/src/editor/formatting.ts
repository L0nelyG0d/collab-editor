/**
 * Formatting choices offered by the toolbar. Documents store only these ids
 * (never CSS), and rendering maps an id back to CSS: a value written by
 * another client that is not on these lists renders as nothing.
 */

export interface Choice {
  id: string
  label: string
}

/** Literata is the document face (DESIGN.md); the rest are bundled or web-safe. */
export const FONT_FAMILIES = [
  { id: 'literata', label: 'Literata', css: "'Literata Variable', Georgia, serif" },
  { id: 'schibsted', label: 'Schibsted Grotesk', css: "'Schibsted Grotesk Variable', system-ui, sans-serif" },
  { id: 'georgia', label: 'Georgia', css: 'Georgia, serif' },
  { id: 'arial', label: 'Arial', css: 'Arial, Helvetica, sans-serif' },
  { id: 'mono', label: 'Monospace', css: "ui-monospace, Menlo, Consolas, 'Courier New', monospace" },
] as const

export const DEFAULT_FONT = 'literata'

/** Pixels; 18 is the document's body size. */
export const FONT_SIZES = [12, 14, 16, 18, 20, 24, 30, 36] as const
export const DEFAULT_FONT_SIZE = 18

/** Text colours, each at least 4.5:1 on the page. */
export const TEXT_COLORS = [
  { id: 'grey', label: 'Grey', value: '#536072' },
  { id: 'red', label: 'Red', value: '#B4232F' },
  { id: 'rose', label: 'Rose', value: '#C2255C' },
  { id: 'orange', label: 'Orange', value: '#A85400' },
  { id: 'green', label: 'Green', value: '#08775A' },
  { id: 'teal', label: 'Teal', value: '#0B6E99' },
  { id: 'blue', label: 'Blue', value: '#2142C4' },
  { id: 'purple', label: 'Purple', value: '#6D3BD1' },
] as const

/** Highlights light enough that ink text on them stays above 4.5:1. */
export const HIGHLIGHTS = [
  { id: 'yellow', label: 'Yellow', value: '#FFF1A8' },
  { id: 'green', label: 'Green', value: '#D5F2E3' },
  { id: 'blue', label: 'Blue', value: '#DCE7FF' },
  { id: 'pink', label: 'Pink', value: '#FADDE8' },
  { id: 'orange', label: 'Orange', value: '#FFE2C2' },
  { id: 'purple', label: 'Purple', value: '#E9DFFC' },
] as const

export const ALIGNMENTS = ['left', 'center', 'right', 'justify'] as const
export type Alignment = (typeof ALIGNMENTS)[number]

const byId = <T extends { id: string }>(list: readonly T[], v: unknown) => (typeof v === 'string' ? list.find((x) => x.id === v) : undefined)

export function fontFamilyStyle(v: unknown): string | null {
  const f = byId(FONT_FAMILIES, v)
  return f ? `font-family: ${f.css}` : null
}

export function fontSizeStyle(v: unknown): string | null {
  return typeof v === 'number' && (FONT_SIZES as readonly number[]).includes(v) ? `font-size: ${v}px` : null
}

export function textColorStyle(v: unknown): string | null {
  const c = byId(TEXT_COLORS, v)
  return c ? `color: ${c.value}` : null
}

export function highlightStyle(v: unknown): string | null {
  const h = byId(HIGHLIGHTS, v)
  return h ? `background-color: ${h.value}` : null
}

/** Left is the default and renders nothing. */
export function alignStyle(v: unknown): string | null {
  return typeof v === 'string' && v !== 'left' && (ALIGNMENTS as readonly string[]).includes(v) ? `text-align: ${v}` : null
}

export function isAlignment(v: unknown): v is Alignment {
  return typeof v === 'string' && (ALIGNMENTS as readonly string[]).includes(v)
}

const ALLOWED_PROTOCOLS = new Set(['http:', 'https:', 'mailto:'])
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

/** True only for absolute http, https or mailto URLs (links from peers are checked with this too). */
export function isAllowedHref(href: unknown): boolean {
  if (typeof href !== 'string' || href !== href.trim() || !href) return false
  try {
    const u = new URL(href)
    if (!ALLOWED_PROTOCOLS.has(u.protocol)) return false
    if (u.protocol === 'mailto:') return EMAIL.test(decodeURIComponent(u.pathname))
    return u.hostname.length > 0
  } catch {
    return false
  }
}

export type LinkCheck = { ok: true; url: string } | { ok: false; error: string }

const LINK_ERROR = 'Use a web address (https://…) or an email address (mailto:…).'

/** What someone typed into the link field: "example.com" becomes https://example.com/. */
export function validateLinkInput(input: string): LinkCheck {
  const text = input.trim()
  if (!text) return { ok: false, error: 'Enter a web address.' }
  const hasScheme = /^[a-z][a-z0-9+.-]*:/i.test(text)
  let candidate = text
  if (!hasScheme) {
    // A bare domain such as example.com or www.example.org/page.
    if (!/^[\w-]+(\.[\w-]+)+([/?#].*)?$/.test(text)) return { ok: false, error: LINK_ERROR }
    candidate = `https://${text}`
  }
  try {
    const url = new URL(candidate)
    const normalized = url.protocol === 'mailto:' ? candidate : url.href
    return isAllowedHref(normalized) ? { ok: true, url: normalized } : { ok: false, error: LINK_ERROR }
  } catch {
    return { ok: false, error: LINK_ERROR }
  }
}
