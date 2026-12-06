import { useCallback, useEffect, useId, useState, type FormEvent } from 'react'
import { encodeDocState } from '../collab/versions'
import { fullTime, relativeTime } from '../lib/time'
import { ApiError } from '../services/http'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { Version, VersionWithState } from '../services/types'
import type * as Y from 'yjs'

/** Saved versions of a document: save (owner, editors), list, open a preview. */
export function VersionsPanel({
  docId,
  doc,
  canSave,
  onPreview,
}: {
  docId: string
  doc: Y.Doc
  canSave: boolean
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

  async function onSave(e: FormEvent) {
    e.preventDefault()
    const n = name.trim()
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

  return (
    <>
      {canSave && (
        <form className="side-form" onSubmit={onSave} noValidate>
          <div className="field">
            <label htmlFor={`${id}-name`}>Version name</label>
            <input id={`${id}-name`} value={name} onChange={(e) => setName(e.target.value)} placeholder="Before the review" />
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
              <button
                type="button"
                className="button button--quiet version__open"
                aria-label={`Preview “${v.name}”`}
                onClick={() => void preview(v)}
              >
                Preview
              </button>
            </li>
          ))}
        </ul>
      )}
    </>
  )
}
