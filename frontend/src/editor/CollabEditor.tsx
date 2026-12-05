import Collaboration from '@tiptap/extension-collaboration'
import CollaborationCaret from '@tiptap/extension-collaboration-caret'
import { EditorContent, useEditor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import { useEffect, useRef } from 'react'
import type { CollabSession } from '../collab/useCollab'
import type { AwarenessUser } from '../collab/inks'
import { renderCaret, renderSelection } from './carets'
import { Margin } from './Margin'
import './CollabEditor.css'

/** Name of the Y.XmlFragment that holds the document body. Every client must agree on it. */
export const BODY_FIELD = 'default'

interface Props {
  session: CollabSession
  user: AwarenessUser
  editable: boolean
  title: string
}

export function CollabEditor({ session, user, editable, title }: Props) {
  const { doc, provider } = session
  const pageRef = useRef<HTMLDivElement>(null)

  const editor = useEditor(
    {
      extensions: [
        // Yjs brings its own history; StarterKit's would fight it.
        StarterKit.configure({ undoRedo: false }),
        Collaboration.configure({ document: doc, field: BODY_FIELD }),
        CollaborationCaret.configure({
          provider,
          user,
          render: renderCaret,
          selectionRender: renderSelection,
        }),
      ],
      editable,
      shouldRerenderOnTransaction: false,
      editorProps: {
        attributes: {
          class: 'doc-prose',
          role: 'textbox',
          'aria-multiline': 'true',
          'aria-label': `Text of “${title}”`,
        },
      },
    },
    [doc, provider],
  )

  useEffect(() => {
    if (editor && editor.isEditable !== editable) editor.setEditable(editable)
    editor?.view.dom.setAttribute('aria-readonly', String(!editable))
  }, [editor, editable])

  useEffect(() => {
    editor?.view.dom.setAttribute('aria-label', `Text of “${title}”`)
  }, [editor, title])

  useEffect(() => {
    if (editor && !editor.isDestroyed) editor.commands.updateUser(user)
  }, [editor, user])

  return (
    <div className="sheet-row" ref={pageRef}>
      {editor && <Margin editor={editor} containerRef={pageRef} self={user} />}
      <article className="page">
        <EditorContent editor={editor} />
      </article>
    </div>
  )
}
