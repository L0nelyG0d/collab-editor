import Collaboration from '@tiptap/extension-collaboration'
import { EditorContent, useEditor } from '@tiptap/react'
import StarterKit from '@tiptap/starter-kit'
import { useEffect, useMemo } from 'react'
import { docFromState } from '../collab/versions'
import { fullTime } from '../lib/time'
import type { VersionWithState } from '../services/types'
import { BODY_FIELD } from './CollabEditor'

/** A saved version, read-only, on the page where the document usually is. */
export function VersionPreview({
  version,
  canRestore,
  onRestore,
  onBack,
}: {
  version: VersionWithState
  canRestore: boolean
  onRestore: () => void
  onBack: () => void
}) {
  const doc = useMemo(() => docFromState(version.state), [version])
  useEffect(() => () => doc.destroy(), [doc])

  const editor = useEditor(
    {
      extensions: [StarterKit.configure({ undoRedo: false }), Collaboration.configure({ document: doc, field: BODY_FIELD })],
      editable: false,
      shouldRerenderOnTransaction: false,
      editorProps: {
        attributes: {
          class: 'doc-prose',
          role: 'textbox',
          'aria-multiline': 'true',
          'aria-readonly': 'true',
          'aria-label': `Preview of “${version.name}”`,
        },
      },
    },
    [doc],
  )

  return (
    <div className="sheet-row">
      <div className="margin" aria-hidden="true" />
      <article className="page page--preview">
        <div className="preview-bar">
          <p>
            Preview of <strong>{version.name}</strong>, saved by {version.author} on {fullTime(version.createdAt)}.
          </p>
          <div className="preview-bar__actions">
            {canRestore && (
              <button type="button" className="button button--primary" onClick={onRestore}>
                Restore this version
              </button>
            )}
            <button type="button" className="button" onClick={onBack}>
              Back to the document
            </button>
          </div>
        </div>
        <EditorContent editor={editor} />
      </article>
    </div>
  )
}
