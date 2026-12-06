import { Mark, mergeAttributes, type Editor } from '@tiptap/react'
import { MAX_THREAD_ID_LENGTH } from '../collab/comments'


const isThreadId = (v: unknown): v is string => typeof v === 'string' && v.length > 0 && v.length <= MAX_THREAD_ID_LENGTH

/**
 * Marks commented text with its thread id (plan.md: "a TipTap mark stores the
 * thread id"). Comments may overlap, and typing at the edge does not extend one.
 */
export const CommentMark = Mark.create({
  name: 'comment',
  inclusive: false,
  excludes: '',
  addAttributes() {
    return {
      threadId: {
        default: null,
        parseHTML: (el) => el.getAttribute('data-thread-id'),
        // The id comes from other clients: only ever an attribute value, never markup or style.
        renderHTML: (attrs) => (isThreadId(attrs.threadId) ? { 'data-thread-id': attrs.threadId } : {}),
      },
    }
  },
  parseHTML() {
    return [{ tag: 'span[data-thread-id]' }]
  },
  renderHTML({ HTMLAttributes }) {
    return ['span', mergeAttributes(HTMLAttributes, { class: 'comment-mark' }), 0]
  },
})

/** Removes the comment mark of one thread wherever it appears. */
export function removeThreadMark(editor: Editor, threadId: string): void {
  const type = editor.schema.marks.comment
  const { tr } = editor.state
  editor.state.doc.descendants((node, pos) => {
    for (const mark of node.marks) {
      if (mark.type === type && mark.attrs.threadId === threadId) tr.removeMark(pos, pos + node.nodeSize, mark)
    }
  })
  if (tr.docChanged) editor.view.dispatch(tr)
}
