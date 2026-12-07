import Collaboration from '@tiptap/extension-collaboration'
import CollaborationCaret from '@tiptap/extension-collaboration-caret'
import { EditorContent, useEditor, type Editor } from '@tiptap/react'
import { useEffect, useRef, useState } from 'react'
import type { CollabSession } from '../collab/useCollab'
import type { AwarenessUser } from '../collab/inks'
import { renderCaret, renderSelection } from './carets'
import { documentExtensions } from './extensions'
import { Margin } from './Margin'
import { LinkDialog, ShortcutsDialog, Toolbar } from './Toolbar'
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
  /** Show the formatting toolbar (owners and editors; viewers never see it). */
  canFormat?: boolean
}

export function CollabEditor({ session, user, editable, title, onEditor, onIncompatible, canFormat = false }: Props) {
  const [dialog, setDialog] = useState<'link' | 'shortcuts' | null>(null)
  // Keyboard shortcuts open the dialogs only where the toolbar is offered.
  const formatRef = useRef(canFormat)
  formatRef.current = canFormat
  const editableRef = useRef(editable)
  editableRef.current = editable
  const onIncompatibleRef = useRef(onIncompatible)
  onIncompatibleRef.current = onIncompatible
  const { doc, provider } = session
  const pageRef = useRef<HTMLDivElement>(null)

  const editor = useEditor(
    {
      extensions: [
        ...documentExtensions({
          onLink: () => formatRef.current && editableRef.current && setDialog('link'),
          onShortcuts: () => formatRef.current && setDialog('shortcuts'),
        }),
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

  // The link dialog changes the text: close it when the editor locks.
  useEffect(() => {
    if (!editable) setDialog((d) => (d === 'link' ? null : d))
  }, [editable])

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
    <div className="editor-stack">
      {editor && canFormat && (
        <Toolbar
          editor={editor}
          disabled={!editable}
          onLink={() => setDialog('link')}
          onShortcuts={() => setDialog('shortcuts')}
        />
      )}
      <div className="sheet-row" ref={pageRef}>
        {editor && <Margin editor={editor} containerRef={pageRef} self={user} />}
        <article className="page">
          <EditorContent editor={editor} />
        </article>
      </div>
      {editor && editable && dialog === 'link' && <LinkDialog editor={editor} onClose={() => setDialog(null)} />}
      {dialog === 'shortcuts' && <ShortcutsDialog onClose={() => setDialog(null)} />}
    </div>
  )
}
