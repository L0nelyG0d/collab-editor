import { memo, useCallback, useEffect, useId, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { AppHeader } from '../components/AppHeader'
import { appendPage, ShowMore, useShowMore } from '../components/ShowMore'
import { fullTime, relativeTime } from '../lib/time'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { DocumentInfo, DocumentPage } from '../services/types'
import './DashboardPage.css'

type ListState =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  /** `nextCursor` continues the trash after the loaded pages; null when everything is shown. */
  | { status: 'ready'; docs: DocumentInfo[]; nextCursor: string | null }

/** The caller's trashed documents: restore them or delete them for good. */
export function TrashPage() {
  const api = useApi()
  const [list, setList] = useState<ListState>({ status: 'loading' })
  const [announcement, setAnnouncement] = useState('')
  const headingRef = useRef<HTMLHeadingElement>(null)
  const tbodyRef = useRef<HTMLTableSectionElement>(null)
  /** Bumped by every full load, so a "Show more" page from before it is dropped. */
  const loadSeq = useRef(0)
  const listRef = useRef(list)
  useEffect(() => {
    listRef.current = list
  }, [list])

  const fetchMore = useCallback(async (): Promise<DocumentPage | null> => {
    const current = listRef.current
    if (current.status !== 'ready' || !current.nextCursor) return null
    const seq = loadSeq.current
    const page = await api.listDocuments({ trashed: true, cursor: current.nextCursor })
    return seq === loadSeq.current ? page : null
  }, [api])
  const appendMore = useCallback((page: DocumentPage) => {
    setList((s) => (s.status === 'ready' ? { ...s, docs: appendPage(s.docs, page.documents), nextCursor: page.nextCursor } : s))
  }, [])
  const refill = list.status === 'ready' && list.docs.length === 0 && list.nextCursor !== null
  const { more, showMore, announcement: moreAnnouncement, resetMore } = useShowMore(tbodyRef, fetchMore, appendMore, refill)

  const load = useCallback(async () => {
    const seq = ++loadSeq.current
    setList({ status: 'loading' })
    resetMore()
    try {
      const page = await api.listDocuments({ trashed: true })
      if (seq === loadSeq.current) setList({ status: 'ready', docs: page.documents, nextCursor: page.nextCursor })
    } catch (err) {
      if (seq === loadSeq.current) setList({ status: 'error', message: describeError(err, 'list') })
    }
  }, [api, resetMore])

  useEffect(() => {
    void load()
  }, [load])

  // Stable, so that restoring or deleting one row leaves the other (memoised) rows alone (#363).
  const removeDoc = useCallback((doc: DocumentInfo, message: string) => {
    setList((s) => (s.status === 'ready' ? { ...s, docs: s.docs.filter((d) => d.id !== doc.id) } : s))
    setAnnouncement(message)
    headingRef.current?.focus()
  }, [])
  const restored = useCallback(
    (doc: DocumentInfo) => removeDoc(doc, `Restored “${doc.title}”. It is back in your documents.`),
    [removeDoc],
  )
  const deleted = useCallback((doc: DocumentInfo) => removeDoc(doc, `Deleted “${doc.title}” for good.`), [removeDoc])

  return (
    <div className="app">
      <AppHeader />
      <main className="dashboard">
        <div className="dashboard__sheet">
          <div className="dashboard__head">
            <h1 ref={headingRef} tabIndex={-1}>
              Trash
            </h1>
            <Link to="/">Back to documents</Link>
          </div>
          <p className="dashboard__quiet">Documents in the trash are deleted for good after 30 days.</p>

          <p className="visually-hidden" role="status">
            {announcement}
          </p>
          <p className="visually-hidden" role="status">
            {moreAnnouncement}
          </p>

          {list.status === 'loading' && <p className="dashboard__quiet">Loading the trash…</p>}

          {list.status === 'error' && (
            <div className="notice notice--error" role="alert">
              <p className="dashboard__error-text">{list.message}</p>
              <button type="button" className="button" onClick={() => void load()}>
                Try again
              </button>
            </div>
          )}

          {list.status === 'ready' && list.docs.length === 0 && !list.nextCursor && (
            <div className="dashboard__empty">
              <p>The trash is empty.</p>
            </div>
          )}

          {list.status === 'ready' && list.docs.length > 0 && (
            <table className="doc-table">
              <caption className="visually-hidden">Your trashed documents, most recently trashed first</caption>
              <thead>
                <tr>
                  <th scope="col">Title</th>
                  <th scope="col">Moved to trash</th>
                  <th scope="col">
                    <span className="visually-hidden">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody ref={tbodyRef}>
                {list.docs.map((doc) => (
                  <TrashRow key={doc.id} doc={doc} onRestored={restored} onDeleted={deleted} />
                ))}
              </tbody>
            </table>
          )}

          {list.status === 'ready' && list.nextCursor && <ShowMore more={more} onMore={() => void showMore()} />}
        </div>
      </main>
    </div>
  )
}

/**
 * Memoised: a change to the trash (a row restored, deleted or appended) draws only the rows it changes, not
 * every row on the page again (#363).
 */
const TrashRow = memo(function TrashRow({
  doc,
  onRestored,
  onDeleted,
}: {
  doc: DocumentInfo
  onRestored: (doc: DocumentInfo) => void
  onDeleted: (doc: DocumentInfo) => void
}) {
  const api = useApi()
  const id = useId()
  const [confirming, setConfirming] = useState(false)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const deleteButtonRef = useRef<HTMLButtonElement>(null)
  const keepButtonRef = useRef<HTMLButtonElement>(null)
  const wasConfirming = useRef(false)

  // Open the question on "Keep it"; closing it returns focus to the button that asked.
  useEffect(() => {
    if (confirming) keepButtonRef.current?.focus()
    else if (wasConfirming.current) deleteButtonRef.current?.focus()
    wasConfirming.current = confirming
  }, [confirming])

  async function run(action: () => Promise<unknown>, done: (doc: DocumentInfo) => void, kind: 'restore' | 'delete') {
    setPending(true)
    setError(null)
    try {
      await action()
      done(doc)
    } catch (err) {
      setError(describeError(err, kind))
      setPending(false)
    }
  }

  const trashedAt = doc.trashedAt ?? doc.updatedAt

  return (
    <tr className="doc-row">
      <td className="doc-row__title" data-label="Title">
        <span className="doc-row__name">{doc.title}</span>
        {confirming && (
          <div className="doc-row__confirm" role="group" aria-label={`Delete “${doc.title}” forever`}>
            <p>Delete this document for good? Its text, versions and sharing go with it. This can't be undone.</p>
            <div className="doc-row__confirm-actions">
              <button
                type="button"
                className="button button--danger"
                disabled={pending}
                onClick={() => void run(() => api.deleteDocument(doc.id, { permanent: true }), onDeleted, 'delete')}
              >
                {pending ? 'Deleting…' : 'Delete forever'}
              </button>
              <button
                ref={keepButtonRef}
                type="button"
                className="button"
                disabled={pending}
                onClick={() => {
                  setError(null)
                  setConfirming(false)
                }}
              >
                Keep it
              </button>
            </div>
          </div>
        )}
        {error && (
          <p className="field__error doc-row__error" id={`${id}-error`} role="alert">
            {error}
          </p>
        )}
      </td>
      <td className="doc-row__meta" data-label="Moved to trash">
        <time dateTime={trashedAt} title={fullTime(trashedAt)}>
          {relativeTime(trashedAt)}
        </time>
      </td>
      <td className="doc-row__actions">
        {!confirming && (
          <>
            <button
              type="button"
              className="button button--quiet"
              aria-label={`Restore “${doc.title}”`}
              disabled={pending}
              onClick={() => void run(() => api.restoreDocument(doc.id), onRestored, 'restore')}
            >
              Restore
            </button>
            <button
              ref={deleteButtonRef}
              type="button"
              className="button button--quiet doc-row__delete"
              aria-label={`Delete “${doc.title}” forever`}
              disabled={pending}
              onClick={() => setConfirming(true)}
            >
              Delete forever
            </button>
          </>
        )}
      </td>
    </tr>
  )
})
