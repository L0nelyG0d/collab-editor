import type { JSONContent } from '@tiptap/core'
import { describe, expect, it } from 'vitest'
import { docToHtml, docToMarkdown, exportFileName } from './exportDoc'

const text = (t: string, marks?: JSONContent['marks']): JSONContent => ({ type: 'text', text: t, ...(marks ? { marks } : {}) })
const p = (...content: JSONContent[]): JSONContent => ({ type: 'paragraph', content })
const doc = (...content: JSONContent[]): JSONContent => ({ type: 'doc', content })
const link = (href: string) => ({ type: 'link', attrs: { href } })

describe('docToMarkdown', () => {
  it('writes headings, paragraphs, marks and links', () => {
    const md = docToMarkdown(
      doc(
        { type: 'heading', attrs: { level: 2 }, content: [text('Plan')] },
        p(text('Ship '), text('this', [{ type: 'bold' }]), text(' and '), text('that', [{ type: 'italic' }]), text(' '), text('gone', [{ type: 'strike' }])),
        p(text('See '), text('the site', [link('https://example.com/a b')]), text(' or '), text('mail', [link('mailto:a@example.com')])),
      ),
    )
    expect(md).toBe(
      '## Plan\n\nShip **this** and *that* ~~gone~~\n\nSee [the site](https://example.com/a%20b) or [mail](mailto:a@example.com)\n',
    )
  })

  it('drops links that are not http, https or mailto, keeping their text', () => {
    const md = docToMarkdown(doc(p(text('click', [link('javascript:alert(1)')]), text(' '), text('data', [link('data:text/html,x')]))))
    expect(md).toBe('click data\n')
  })

  it('escapes Markdown syntax and raw HTML in the text', () => {
    const md = docToMarkdown(doc(p(text('# not a heading *nor* <b>bold</b> [x](y) a_b &amp;')), p(text('1. not a list')), p(text('- nor this'))))
    expect(md).toBe('\\# not a heading \\*nor\\* \\<b\\>bold\\</b\\> \\[x\\](y) a\\_b \\&amp;\n\n1\\. not a list\n\n\\- nor this\n')
  })

  it('moves spaces outside emphasis so it still renders', () => {
    expect(docToMarkdown(doc(p(text('a'), text(' bold ', [{ type: 'bold' }]), text('b'))))).toBe('a **bold** b\n')
  })

  it('writes lists, task lists, quotes, code, rules and line breaks', () => {
    const md = docToMarkdown(
      doc(
        { type: 'bulletList', content: [{ type: 'listItem', content: [p(text('one'))] }, { type: 'listItem', content: [p(text('two')), { type: 'bulletList', content: [{ type: 'listItem', content: [p(text('inner'))] }] }] }] },
        { type: 'orderedList', attrs: { start: 3 }, content: [{ type: 'listItem', content: [p(text('three'))] }, { type: 'listItem', content: [p(text('four'))] }] },
        { type: 'taskList', content: [{ type: 'taskItem', attrs: { checked: true }, content: [p(text('done'))] }, { type: 'taskItem', attrs: { checked: false }, content: [p(text('todo'))] }] },
        { type: 'blockquote', content: [p(text('quoted')), p(text('more'))] },
        { type: 'codeBlock', attrs: { language: 'ts' }, content: [text('const a = `x`\n```')] },
        { type: 'horizontalRule' },
        p(text('line'), { type: 'hardBreak' }, text('# next')),
        p(text('use '), text('a`b', [{ type: 'code' }])),
      ),
    )
    expect(md).toBe(
      [
        '- one\n- two\n  - inner',
        '3. three\n4. four',
        '- [x] done\n- [ ] todo',
        '> quoted\n>\n> more',
        '````ts\nconst a = `x`\n```\n````',
        '---',
        'line\\\n\\# next',
        'use ``a`b``',
      ].join('\n\n') + '\n',
    )
  })

  it('drops an unsafe code language', () => {
    expect(docToMarkdown(doc({ type: 'codeBlock', attrs: { language: 'js\n# x' }, content: [text('x')] }))).toBe('```\nx\n```\n')
  })

  it('returns an empty string for an empty document', () => {
    expect(docToMarkdown(doc())).toBe('')
  })

  it('does not turn a "!" before a link into an image', () => {
    expect(docToMarkdown(doc(p(text('Wow!'), text('docs', [link('https://example.com/a')]))))).toBe(
      'Wow\\![docs](https://example.com/a)\n',
    )
    expect(docToMarkdown(doc(p(text('Wow!'))))).toBe('Wow!\n')
  })

  it('keeps inline code on one line so it cannot leak raw HTML', () => {
    const md = docToMarkdown(doc(p(text('x\n\n<img src=x onerror=alert(1)>``', [{ type: 'code' }]))))
    expect(md).toBe('``` x  <img src=x onerror=alert(1)>`` ```\n')
  })
})

describe('docToHtml', () => {
  it('writes a standalone page with the escaped title', () => {
    const html = docToHtml(doc(p(text('Hi'))), 'Q&A <draft>')
    expect(html).toMatch(/^<!DOCTYPE html>\n<html lang="en">/)
    expect(html).toContain('<meta charset="utf-8">')
    expect(html).toContain('<title>Q&amp;A &lt;draft&gt;</title>')
    expect(html).toContain('<p>Hi</p>')
  })

  it('escapes text and attribute values', () => {
    const html = docToHtml(doc(p(text('<script>alert("x")</script> & \'y\''))), 'T')
    expect(html).toContain('<p>&lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt; &amp; &#39;y&#39;</p>')
    expect(html).not.toContain('<script>')
  })

  it('keeps safe links only, with an escaped href', () => {
    const html = docToHtml(
      doc(p(text('ok', [link('https://example.com/?a=1&b="2"')]), text('bad', [link('javascript:alert(1)')]))),
      'T',
    )
    expect(html).toContain('<a href="https://example.com/?a=1&amp;b=%222%22" rel="noopener noreferrer">ok</a>')
    expect(html).toContain('bad</p>')
    expect(html).not.toContain('javascript:')
  })

  it('writes structure, marks and alignment from the allowed list only', () => {
    const html = docToHtml(
      doc(
        { type: 'heading', attrs: { level: 1, textAlign: 'center' }, content: [text('Title')] },
        { type: 'paragraph', attrs: { textAlign: 'x; background:url(evil)' }, content: [text('b', [{ type: 'bold' }, { type: 'italic' }, { type: 'underline' }, { type: 'strike' }, { type: 'code' }])] },
        { type: 'bulletList', content: [{ type: 'listItem', content: [p(text('a'))] }] },
        { type: 'orderedList', attrs: { start: 2 }, content: [{ type: 'listItem', content: [p(text('b'))] }] },
        { type: 'taskList', content: [{ type: 'taskItem', attrs: { checked: true }, content: [p(text('done'))] }] },
        { type: 'blockquote', content: [p(text('q'))] },
        { type: 'codeBlock', attrs: { language: 'ts' }, content: [text('a < b')] },
        { type: 'horizontalRule' },
        p(text('x'), { type: 'hardBreak' }, text('y', [{ type: 'comment', attrs: { threadId: 't1' } }])),
      ),
      'T',
    )
    expect(html).toContain('<h1 style="text-align: center">Title</h1>')
    expect(html).toContain('<p><strong><em><u><s><code>b</code></s></u></em></strong></p>')
    expect(html).not.toContain('evil')
    expect(html).toContain('<ul><li><p>a</p></li></ul>')
    expect(html).toContain('<ol start="2"><li><p>b</p></li></ol>')
    expect(html).toContain('<ul class="task-list"><li><input type="checkbox" disabled checked> <p>done</p></li></ul>')
    expect(html).toContain('<blockquote><p>q</p></blockquote>')
    expect(html).toContain('<pre><code>a &lt; b</code></pre>')
    expect(html).toContain('<hr>')
    expect(html).toContain('<p>x<br>y</p>')
    expect(html).not.toContain('t1')
  })
})

describe('exportFileName', () => {
  it.each([
    ['Launch plan', 'md', 'Launch plan.md'],
    ['a/b\\c:d*e?f"g<h>i|j', 'html', 'a-b-c-d-e-f-g-h-i-j.html'],
    ['  ..hidden  ', 'md', 'hidden.md'],
    ['', 'md', 'Untitled.md'],
  ] as const)('%s -> %s', (title, ext, name) => {
    expect(exportFileName(title, ext)).toBe(name)
  })
})
