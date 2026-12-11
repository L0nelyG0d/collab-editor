import type { JSONContent } from '@tiptap/core'
import { alignStyle, isAllowedHref } from './formatting'

/**
 * Downloads of the open document, written from the editor's JSON (not its
 * DOM), so only the schema's nodes and marks reach the file: text is escaped,
 * links keep the editor's rule (http, https, mailto only) and styles come
 * from the allowed lists. Comment marks and text styles are left out.
 */

type Mark = NonNullable<JSONContent['marks']>[number]

const safeHref = (mark: Mark | undefined): string | null => {
  const href = mark?.attrs?.href
  if (!isAllowedHref(href)) return null
  // Web addresses in their normalized form (spaces and quotes percent-encoded).
  return href.startsWith('mailto:') ? (href as string) : new URL(href as string).href
}
const markOf = (node: JSONContent, type: string) => node.marks?.find((m) => m.type === type)

// ---------- HTML ----------

const HTML_ESCAPES: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }

export function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => HTML_ESCAPES[c])
}

const HTML_MARKS: [string, string][] = [
  ['bold', 'strong'],
  ['italic', 'em'],
  ['underline', 'u'],
  ['strike', 's'],
  ['code', 'code'],
]

function htmlInline(node: JSONContent): string {
  if (node.type === 'hardBreak') return '<br>'
  if (node.type !== 'text') return htmlChildren(node)
  let out = escapeHtml(node.text ?? '')
  for (const [type, tag] of [...HTML_MARKS].reverse()) {
    if (markOf(node, type)) out = `<${tag}>${out}</${tag}>`
  }
  const href = safeHref(markOf(node, 'link'))
  return href ? `<a href="${escapeHtml(href)}" rel="noopener noreferrer">${out}</a>` : out
}

function htmlChildren(node: JSONContent): string {
  return (node.content ?? []).map(htmlNode).join('')
}

function alignAttr(node: JSONContent): string {
  const style = alignStyle(node.attrs?.textAlign)
  return style ? ` style="${escapeHtml(style)}"` : ''
}

/** Block nodes that export as their children inside one fixed tag pair. */
const WRAPPERS = new Map<string, [string, string]>([
  ['bulletList', ['<ul>', '</ul>']],
  ['listItem', ['<li>', '</li>']],
  ['taskList', ['<ul class="task-list">', '</ul>']],
  ['blockquote', ['<blockquote>', '</blockquote>']],
])

function htmlNode(node: JSONContent): string {
  const wrapper = WRAPPERS.get(node.type ?? '')
  if (wrapper) return `${wrapper[0]}${htmlChildren(node)}${wrapper[1]}`
  switch (node.type) {
    case 'paragraph':
      return `<p${alignAttr(node)}>${htmlChildren(node)}</p>`
    case 'heading': {
      const level = clampLevel(node.attrs?.level)
      return `<h${level}${alignAttr(node)}>${htmlChildren(node)}</h${level}>`
    }
    case 'orderedList': {
      const start = listStart(node)
      return `<ol${start === 1 ? '' : ` start="${start}"`}>${htmlChildren(node)}</ol>`
    }
    case 'taskItem':
      return `<li><input type="checkbox" disabled${node.attrs?.checked ? ' checked' : ''}> ${htmlChildren(node)}</li>`
    case 'codeBlock':
      return `<pre><code>${escapeHtml(plainText(node))}</code></pre>`
    case 'horizontalRule':
      return '<hr>'
    case 'text':
    case 'hardBreak':
      return htmlInline(node)
    default:
      return htmlChildren(node)
  }
}

const HTML_STYLE = `body{max-width:68ch;margin:40px auto;padding:0 24px;font:18px/1.65 Georgia,serif;color:#1f2933}
pre{background:#f3f5f8;padding:12px;overflow:auto}blockquote{border-left:3px solid #cbd2d9;margin-left:0;padding-left:16px}
.task-list{list-style:none;padding-left:0}.task-list p{display:inline}`

/** A standalone HTML page of the document. */
export function docToHtml(doc: JSONContent, title: string): string {
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${escapeHtml(title)}</title>
<style>${HTML_STYLE}</style>
</head>
<body>
${(doc.content ?? []).map(htmlNode).join('\n')}
</body>
</html>
`
}

// ---------- Markdown ----------

/** Characters with inline meaning in CommonMark; raw HTML is escaped too, so nothing renders as markup. */
function escapeMarkdownText(s: string): string {
  return s.replace(/[\\`*_[\]<>~|]/g, '\\$&').replace(/&(?=#?\w+;)/g, '\\&')
}

/** Text at the start of a line that would begin a heading, quote, list or rule. */
function escapeLineStart(line: string): string {
  const trimmed = line.replace(/^[ \t]+/, '')
  const ordered = /^(\d{1,9})([.)])/.exec(trimmed)
  if (ordered) return `${ordered[1]}\\${trimmed.slice(ordered[1].length)}`
  return /^[#>+\-=]/.test(trimmed) ? `\\${trimmed}` : trimmed
}

const MD_MARKS: [string, string][] = [
  ['bold', '**'],
  ['italic', '*'],
  ['strike', '~~'],
]

function longestRun(s: string, ch: string): number {
  let best = 0
  let run = 0
  for (const c of s) {
    run = c === ch ? run + 1 : 0
    best = Math.max(best, run)
  }
  return best
}

function mdText(node: JSONContent): string {
  // A line ending inside a paragraph could end a code span or start a block: keep it on one line.
  const raw = (node.text ?? '').replace(/\r\n?|\n/g, ' ')
  let core: string
  if (markOf(node, 'code')) {
    const fence = '`'.repeat(longestRun(raw, '`') + 1)
    const pad = raw.startsWith('`') || raw.endsWith('`') ? ' ' : ''
    core = `${fence}${pad}${raw}${pad}${fence}`
  } else {
    core = escapeMarkdownText(raw)
  }
  // Emphasis cannot start or end with a space: keep the spaces outside it.
  const lead = /^\s*/.exec(core)![0]
  const trail = core.length > lead.length ? /\s*$/.exec(core)![0] : ''
  let inner = core.slice(lead.length, core.length - trail.length)
  if (inner) {
    for (const [type, delim] of [...MD_MARKS].reverse()) {
      if (markOf(node, type)) inner = `${delim}${inner}${delim}`
    }
    const href = safeHref(markOf(node, 'link'))
    if (href) inner = `[${inner}](${href.replace(/[ ()<>]/g, (c) => encodeURIComponent(c).replace('(', '%28').replace(')', '%29'))})`
  }
  return lead + inner + trail
}

/** The lines of a paragraph or heading (hard breaks start a new line). */
function mdInline(node: JSONContent): string[] {
  const lines = ['']
  for (const child of node.content ?? []) {
    if (child.type === 'hardBreak') lines.push('')
    else if (child.type === 'text') append(lines, mdText(child))
    else append(lines, mdInline(child).join(' '))
  }
  return lines
}

/** Adds to the last line; a "!" right before a link would make it an image, so it is escaped. */
function append(lines: string[], s: string): void {
  const last = lines.length - 1
  if (s.startsWith('[') && lines[last].endsWith('!')) lines[last] = `${lines[last].slice(0, -1)}\\!`
  lines[last] += s
}

function indent(text: string, first: string, rest: string): string {
  return text
    .split('\n')
    .map((line, i) => (i === 0 ? first + line : line ? rest + line : line))
    .join('\n')
}

function mdListItems(node: JSONContent, marker: (i: number, item: JSONContent) => string): string {
  return (node.content ?? [])
    .map((item, i) => {
      const m = marker(i, item)
      return indent(mdBlocks(item.content ?? [], '\n'), m, ' '.repeat(m.length))
    })
    .join('\n')
}

function mdBlock(node: JSONContent): string {
  switch (node.type) {
    case 'paragraph': {
      const lines = mdInline(node).map(escapeLineStart)
      return lines.join('\\\n')
    }
    case 'heading': {
      const text = mdInline(node).join(' ').trim().replace(/#+$/, (m) => m.replace(/#/g, '\\#'))
      return `${'#'.repeat(clampLevel(node.attrs?.level))} ${text}`
    }
    case 'bulletList':
      return mdListItems(node, () => '- ')
    case 'orderedList': {
      const start = listStart(node)
      return mdListItems(node, (i) => `${start + i}. `)
    }
    case 'taskList':
      return mdListItems(node, (_i, item) => (item.attrs?.checked ? '- [x] ' : '- [ ] '))
    case 'blockquote':
      return mdBlocks(node.content ?? [], '\n\n')
        .split('\n')
        .map((line) => (line ? `> ${line}` : '>'))
        .join('\n')
    case 'codeBlock': {
      const code = plainText(node)
      const fence = '`'.repeat(Math.max(3, longestRun(code, '`') + 1))
      const lang = typeof node.attrs?.language === 'string' && /^[\w+#.-]{1,30}$/.test(node.attrs.language) ? node.attrs.language : ''
      return `${fence}${lang}\n${code}\n${fence}`
    }
    case 'horizontalRule':
      return '---'
    default:
      return mdBlocks(node.content ?? [], '\n\n')
  }
}

/** Blocks inside a list item sit closer together than top-level blocks. */
function mdBlocks(nodes: JSONContent[], separator: string): string {
  return nodes.map(mdBlock).filter((s) => s !== '').join(separator)
}

/** The document as CommonMark (with GitHub task lists and strikethrough). */
export function docToMarkdown(doc: JSONContent): string {
  const out = mdBlocks(doc.content ?? [], '\n\n')
  return out ? `${out}\n` : ''
}

// ---------- shared ----------

function plainText(node: JSONContent): string {
  if (node.type === 'text') return node.text ?? ''
  if (node.type === 'hardBreak') return '\n'
  return (node.content ?? []).map(plainText).join('')
}

function clampLevel(level: unknown): number {
  return typeof level === 'number' && level >= 1 && level <= 6 ? Math.floor(level) : 1
}

function listStart(node: JSONContent): number {
  const start = node.attrs?.start
  return typeof start === 'number' && Number.isInteger(start) && start >= 0 ? start : 1
}

/** A file name from the title, safe on every desktop system. */
export function exportFileName(title: string, ext: 'md' | 'html'): string {
  const base = title
    .replace(/[\\/:*?"<>|\u0000-\u001f]/g, '-')
    .trim()
    .replace(/^\.+/, '')
    .slice(0, 100)
    .trim()
  return `${base || 'Untitled'}.${ext}`
}

/** Saves `content` as a file through the browser's download. */
export function downloadFile(name: string, content: string, type: string): void {
  const url = URL.createObjectURL(new Blob([content], { type }))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.rel = 'noopener'
  document.body.append(a)
  a.click()
  a.remove()
  // Some browsers start the download after click returns.
  setTimeout(() => URL.revokeObjectURL(url), 0)
}
