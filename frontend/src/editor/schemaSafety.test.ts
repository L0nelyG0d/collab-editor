import { Editor, type AnyExtension } from '@tiptap/core'
import Collaboration from '@tiptap/extension-collaboration'
import StarterKit from '@tiptap/starter-kit'
import { afterEach, describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { BODY_FIELD } from './CollabEditor'
import { CommentMark } from './commentMark'
import { documentExtensions } from './extensions'

const editors: Editor[] = []
afterEach(() => editors.splice(0).forEach((e) => e.destroy()))

function mount(doc: Y.Doc, extensions: AnyExtension[], onContentError?: () => void): Editor {
  const element = document.createElement('div')
  document.body.append(element)
  const editor = new Editor({
    element,
    extensions: [...extensions, Collaboration.configure({ document: doc, field: BODY_FIELD })],
    enableContentCheck: true,
    onContentError: () => onContentError?.(),
  })
  editors.push(editor)
  return editor
}

/** The extensions of the build before the toolbar (main at #16): StarterKit and comments. */
const previousBuild = () => [StarterKit.configure({ undoRedo: false }), CommentMark]

/** A document written with every new formatting feature. */
function richDocument(): Uint8Array {
  const doc = new Y.Doc()
  const editor = mount(doc, documentExtensions())
  editor
    .chain()
    .insertContent('<p>Plain words.</p>')
    .insertContent('<p><span style="font-family: Georgia">styled</span> words</p>')
    .run()
  editor.chain().selectAll().setMark('textStyle', { fontFamily: 'georgia', fontSize: 24, color: 'blue', highlight: 'yellow' }).run()
  editor.chain().setTextSelection(1).setTextAlign('center').run()
  editor.chain().focus('end').insertContent('<ul data-type="taskList"><li data-type="taskItem" data-checked="true"><p>Done</p></li></ul>').run()
  return Y.encodeStateAsUpdate(doc)
}

describe('new formatting and older clients', () => {
  it('a document with the new marks and nodes round-trips in this build without a content error', () => {
    const state = richDocument()
    const doc = new Y.Doc()
    Y.applyUpdate(doc, state)
    let errors = 0
    const editor = mount(doc, documentExtensions(), () => errors++)
    expect(errors).toBe(0)
    expect(editor.getHTML()).toContain('Done')
    expect(editor.getHTML()).toContain('font-family')
    expect(Y.encodeStateAsUpdate(doc)).toEqual(Y.encodeStateAsUpdate((() => {
      const d = new Y.Doc()
      Y.applyUpdate(d, state)
      return d
    })()))
  })

  it('an older client hits the content check and leaves the shared document unchanged', () => {
    const state = richDocument()
    const doc = new Y.Doc()
    Y.applyUpdate(doc, state)
    const before = Y.encodeStateAsUpdate(doc)
    const writes: Uint8Array[] = []
    doc.on('update', (u: Uint8Array) => writes.push(u))
    let errors = 0
    mount(doc, previousBuild(), () => errors++)
    expect(errors).toBeGreaterThan(0)
    expect(writes).toEqual([])
    expect(Y.encodeStateAsUpdate(doc)).toEqual(before)
  })
})

describe('formatting attributes from peers are sanitized when rendered', () => {
  it('hostile style values never reach the DOM', () => {
    const doc = new Y.Doc()
    const body = doc.getXmlFragment(BODY_FIELD)
    const p = new Y.XmlElement('paragraph')
    p.setAttribute('textAlign', 'center; background: url(http://evil.example/a)')
    const text = new Y.XmlText()
    text.insert(0, 'Hostile', {
      textStyle: {
        fontFamily: "x; background-image: url('http://evil.example/b')",
        fontSize: '99px; background: url(http://evil.example/c)',
        color: 'url(http://evil.example/d)',
        highlight: 'expression(alert(1))',
      },
    })
    p.insert(0, [text])
    const p2 = new Y.XmlElement('paragraph')
    const linked = new Y.XmlText()
    linked.insert(0, 'click', { link: { href: 'javascript:alert(1)' } })
    p2.insert(0, [linked])
    body.insert(0, [p, p2])

    const editor = mount(doc, documentExtensions())
    const html = editor.view.dom.innerHTML
    expect(html).toContain('Hostile')
    expect(html).not.toMatch(/url\(|expression|javascript:/i)
    expect(editor.view.dom.querySelector('a')?.getAttribute('href')).toBe('')
  })
})
