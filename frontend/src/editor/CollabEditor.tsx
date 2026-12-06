import Collaboration from '@tiptap/extension-collaboration'
import CollaborationCaret from '@tiptap/extension-collaboration-caret'
import { EditorContent, useEditor, type Editor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import { useEffect, useRef } from 'react'
import type { CollabSession } from '../collab/useCollab'
import type { AwarenessUser } from '../collab/inks'
import { renderCaret, renderSelection } from './carets'
import { CommentMark } from './commentMark'
import { Margin } from './Margin'
import './CollabEditor.css'

/** Name of the Y.XmlFragment that holds the document body. Every client must agree on it. */
export const BODY_FIELD = 'default'

interface Props {
  session: CollabSession
  user: AwarenessUser
  editable: boolean
  title: string
  /** Receives the TipTap editor once it exists (and null when it goes away). */
  onEditor?: (editor: Editor | null) => void
  /**
   * The shared document holds content this build's schema cannot show (a
   * newer app wrote it). Syncing must stop: the collaboration layer would
   * otherwise delete that content for everyone.
   */
  onIncompatible?: (error: Error) => void
}

export function CollabEditor({ session, user, editable, title, onEditor, onIncompatible }: Props) {
  const onIncompatibleRef = useRef(onIncompatible)
  onIncompatibleRef.current = onIncompatible
  const { doc, provider } = session
  const pageRef = useRef<HTMLDivElement>(null)

  const editor = useEditor(
    {
      extensions: [
        // Yjs brings its own history; StarterKit's would fight it.
        StarterKit.configure({ undoRedo: false }),
        CommentMark,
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
      // Report content the schema cannot show instead of deleting it from the Yjs document.
      enableContentCheck: true,
      onContentError: ({ error }) => onIncompatibleRef.current?.(error),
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
    onEditor?.(editor)
    return () => onEditor?.(null)
  }, [editor, onEditor])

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
