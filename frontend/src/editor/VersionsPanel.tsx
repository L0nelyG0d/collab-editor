import { useCallback, useEffect, useId, useState, type FormEvent } from 'react'
import { Dialog } from '../components/Dialog'
import { encodeDocState } from '../collab/versions'
import { fullTime, relativeTime } from '../lib/time'
import { ApiError } from '../services/http'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { Role, Version, VersionWithState } from '../services/types'
import type * as Y from 'yjs'

/**
 * Saved versions of a document: save (owner, editors), list, open a preview,
 * delete (the owner any version, an editor only their own; the server decides).
 */
export function VersionsPanel({
  docId,
  doc,
  canSave,
  role,
  me,
  onPreview,
}: {
  docId: string
  doc: Y.Doc
  canSave: boolean
  role: Role
  /** The signed-in username, to tell an editor's own versions. */
  me: string
  onPreview: (v: VersionWithState) => void
}) {
  const api = useApi()
  const id = useId()
  const [versions, setVersions] = useState<Version[] | null>(null)
  const [name, setName] = useState('')
  const [error, setErrorState] = useState<string | null>(null)
  const [notice, setNoticeState] = useState('')
  // One message at a time: a new error hides an old success, and the reverse.
  const setError = (message: string | null) => {
    setErrorState(message)
    if (message) setNoticeState('')
  }
  const setNotice = (message: string) => {
    setNoticeState(message)
    if (message) setErrorState(null)
  }
  const [pending, setPending] = useState(false)
  const [toDelete, setToDelete] = useState<Version | null>(null)
  const [deleting, setDeleting] = useState(false)

  const load = useCallback(async () => {
    try {
      setVersions(await api.listVersions(docId))
    } catch (err) {
      setError(describeError(err, 'list'))
    }
  }, [api, docId])

  useEffect(() => {
    void load()
  }, [load])

  async function onSave(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    // Read the field itself: a submit that follows the last keystroke at once
    // (Enter on a busy device) may run before the state update for that
    // keystroke has rendered (#111).
    const field = e.currentTarget.elements.namedItem('name')
    const n = (field instanceof HTMLInputElement ? field.value : name).trim()
    if (!n) return setError('Give the version a name.')
    setPending(true)
    setError(null)
    try {
      const v = await api.saveVersion(docId, n, encodeDocState(doc))
      setVersions((list) => [v, ...(list ?? [])])
      setName('')
      setNotice(`Saved “${v.name}”.`)
    } catch (err) {
      setError(
        err instanceof ApiError && err.status === 413
          ? 'This document is too large to save as a version (the limit is 8 MiB).'
          : describeError(err, 'create'),
      )
    } finally {
      setPending(false)
    }
  }

  async function preview(v: Version) {
    setError(null)
    try {
      onPreview(await api.getVersion(docId, v.id))
    } catch (err) {
      setError(describeError(err, 'open'))
    }
  }

  const canDelete = (v: Version) => role === 'owner' || (role === 'editor' && v.author === me)

  async function confirmDelete(v: Version) {
    setDeleting(true)
    setError(null)
    try {
      await api.deleteVersion(docId, v.id)
      setVersions((list) => (list ?? []).filter((x) => x.id !== v.id))
      setNotice(`Deleted “${v.name}”.`)
    } catch (err) {
      if (err instanceof ApiError && err.status === 403) {
        setError('You can no longer delete this version. Ask the document owner.')
        void load()
      } else if (err instanceof ApiError && err.status === 404) {
        setError('That version was already deleted.')
        void load()
      } else {
        setError(describeError(err, 'delete'))
      }
    } finally {
      setDeleting(false)
      setToDelete(null)
    }
  }

  return (
    <>
      {canSave && (
        <form className="side-form" onSubmit={onSave} noValidate>
          <div className="field">
            <label htmlFor={`${id}-name`}>Version name</label>
            <input id={`${id}-name`} name="name" value={name} onChange={(e) => setName(e.target.value)} placeholder="Before the review" />
          </div>
          <button type="submit" className="button button--primary" disabled={pending}>
            {pending ? 'Saving…' : 'Save version'}
          </button>
        </form>
      )}
      {error && (
        <p className="field__error side-error" role="alert">
          {error}
        </p>
      )}
      <p className="visually-hidden" role="status">
        {notice}
      </p>
      {versions === null && !error && <p className="side-quiet">Loading versions…</p>}
      {versions?.length === 0 && (
        <p className="side-quiet">
          No versions yet.{canSave ? ' Save one before a big change, so you can come back to it.' : ''}
        </p>
      )}
      {versions && versions.length > 0 && (
        <ul className="side-list">
          {versions.map((v) => (
            <li key={v.id} className="version">
              <span className="version__name">{v.name}</span>
              <span className="version__meta">
                by {v.author},{' '}
                <time dateTime={v.createdAt} title={fullTime(v.createdAt)}>
                  {relativeTime(v.createdAt)}
                </time>
              </span>
              <div className="version__actions">
                <button
                  type="button"
                  className="button button--quiet"
                  aria-label={`Preview “${v.name}”`}
                  onClick={() => void preview(v)}
                >
                  Preview
                </button>
                {canDelete(v) && (
                  <button
                    type="button"
                    className="button button--quiet"
                    aria-label={`Delete “${v.name}”`}
                    onClick={() => setToDelete(v)}
                  >
                    Delete
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
      {toDelete && (
        <Dialog title={`Delete “${toDelete.name}”? This cannot be undone.`} onClose={() => setToDelete(null)}>
          <div className="version-dialog__actions">
            <button type="button" className="button" onClick={() => setToDelete(null)}>
              Cancel
            </button>
            <button type="button" className="button button--danger" disabled={deleting} onClick={() => void confirmDelete(toDelete)}>
              {deleting ? 'Deleting…' : 'Delete'}
            </button>
          </div>
        </Dialog>
      )}
    </>
  )
}
