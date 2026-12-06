import { useCallback, useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import { useUser } from '../auth/AuthContext'
import { validateTitle } from '../auth/validation'
import { AppHeader } from '../components/AppHeader'
import { fullTime, relativeTime } from '../lib/time'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { DocumentInfo, Role } from '../services/types'
import './DashboardPage.css'

type ListState = { status: 'loading' } | { status: 'error'; message: string } | { status: 'ready'; docs: DocumentInfo[] }

const ROLE_LABEL: Record<Role, string> = { owner: 'Owner', editor: 'Editor', viewer: 'Viewer' }

/** Newest edit first. Compares instants, not strings: RFC 3339 allows varying fraction digits and offsets. */
export function sortNewestFirst(docs: DocumentInfo[]): DocumentInfo[] {
  return [...docs].sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt))
}

export function DashboardPage() {
  const api = useApi()
  // Set when the editor sends us back (document deleted or access removed).
  const notice = (useLocation().state as { notice?: string } | null)?.notice
  const [list, setList] = useState<ListState>({ status: 'loading' })
  const [announcement, setAnnouncement] = useState('')
  const [creating, setCreating] = useState(false)
  const headingRef = useRef<HTMLHeadingElement>(null)
  const newButtonRef = useRef<HTMLButtonElement>(null)
  const wasCreating = useRef(false)

  // Closing the new-document form returns focus to the button that opened it.
  useEffect(() => {
    if (wasCreating.current && !creating) newButtonRef.current?.focus()
    wasCreating.current = creating
  }, [creating])

  const load = useCallback(async () => {
    setList({ status: 'loading' })
    try {
      setList({ status: 'ready', docs: sortNewestFirst(await api.listDocuments()) })
    } catch (err) {
      setList({ status: 'error', message: describeError(err, 'list') })
    }
  }, [api])

  useEffect(() => {
    void load()
  }, [load])

  const replaceDoc = (doc: DocumentInfo) =>
    setList((s) => (s.status === 'ready' ? { ...s, docs: sortNewestFirst(s.docs.map((d) => (d.id === doc.id ? doc : d))) } : s))

  const removeDoc = (doc: DocumentInfo) => {
    setList((s) => (s.status === 'ready' ? { ...s, docs: s.docs.filter((d) => d.id !== doc.id) } : s))
    setAnnouncement(`Deleted “${doc.title}”.`)
    headingRef.current?.focus()
  }

  return (
    <div className="app">
      <AppHeader />
      <main className="dashboard">
        <div className="dashboard__sheet">
          <div className="dashboard__head">
            <h1 ref={headingRef} tabIndex={-1}>
              Documents
            </h1>
            {!creating && (
              <button
                ref={newButtonRef}
                type="button"
                className="button button--primary"
                onClick={() => setCreating(true)}
              >
                New document
              </button>
            )}
          </div>

          {notice && (
            <p className="notice" role="status">
              {notice}
            </p>
          )}

          {creating && (
            <NewDocumentForm
              onCancel={() => setCreating(false)}
            />
          )}

          <p className="visually-hidden" role="status">
            {announcement}
          </p>

          {list.status === 'loading' && <p className="dashboard__quiet">Loading documents…</p>}

          {list.status === 'error' && (
            <div className="notice notice--error" role="alert">
              <p className="dashboard__error-text">{list.message}</p>
              <button type="button" className="button" onClick={() => void load()}>
                Try again
              </button>
            </div>
          )}

          {list.status === 'ready' && list.docs.length === 0 && !creating && (
            <div className="dashboard__empty">
              <p>No documents yet. Start the first one and invite people to write in it with you.</p>
              <button type="button" className="button button--primary" onClick={() => setCreating(true)}>
                New document
              </button>
            </div>
          )}

          {list.status === 'ready' && list.docs.length > 0 && (
            <table className="doc-table">
              <caption className="visually-hidden">Your documents, most recently edited first</caption>
              <thead>
                <tr>
                  <th scope="col">Title</th>
                  <th scope="col">Owner</th>
                  <th scope="col">Your role</th>
                  <th scope="col">Last edit</th>
                  <th scope="col">
                    <span className="visually-hidden">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {list.docs.map((doc) => (
                  <DocumentRow key={doc.id} doc={doc} onRenamed={replaceDoc} onDeleted={removeDoc} />
                ))}
              </tbody>
            </table>
          )}
        </div>
      </main>
    </div>
  )
}

function NewDocumentForm({ onCancel }: { onCancel: () => void }) {
  const api = useApi()
  const navigate = useNavigate()
  const id = useId()
  const [title, setTitle] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => inputRef.current?.focus(), [])

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    const problem = validateTitle(title)
    setError(problem)
    if (problem) return inputRef.current?.focus()
    setPending(true)
    try {
      const doc = await api.createDocument(title.trim())
      navigate(`/d/${doc.id}`)
    } catch (err) {
      setError(describeError(err, 'create'))
      setPending(false)
    }
  }

  return (
    <form className="new-doc" onSubmit={onSubmit} noValidate aria-label="New document">
      <div className="field new-doc__field">
        <label htmlFor={`${id}-title`}>Title</label>
        <input
          ref={inputRef}
          id={`${id}-title`}
          value={title}
          onChange={(e) => setTitle(e.target.value)}
          onKeyDown={(e) => e.key === 'Escape' && onCancel()}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? `${id}-error` : undefined}
          placeholder="Quarterly plan"
        />
        {error && (
          <p className="field__error" id={`${id}-error`} role="alert">
            {error}
          </p>
        )}
      </div>
      <div className="new-doc__actions">
        <button type="submit" className="button button--primary" disabled={pending}>
          {pending ? 'Creating…' : 'Create document'}
        </button>
        <button type="button" className="button" onClick={onCancel} disabled={pending}>
          Cancel
        </button>
      </div>
    </form>
  )
}

type RowMode = 'view' | 'rename' | 'confirm-delete'

function DocumentRow({
  doc,
  onRenamed,
  onDeleted,
}: {
  doc: DocumentInfo
  onRenamed: (doc: DocumentInfo) => void
  onDeleted: (doc: DocumentInfo) => void
}) {
  const api = useApi()
  const me = useUser()
  const id = useId()
  const [mode, setMode] = useState<RowMode>('view')
  const [draft, setDraft] = useState(doc.title)
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  const renameButtonRef = useRef<HTMLButtonElement>(null)
  const deleteButtonRef = useRef<HTMLButtonElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const keepButtonRef = useRef<HTMLButtonElement>(null)
  const returnFocus = useRef<'rename' | 'delete' | null>(null)

  const canRename = doc.role === 'owner' || doc.role === 'editor'
  const canDelete = doc.role === 'owner'

  useEffect(() => {
    if (mode === 'rename') {
      inputRef.current?.focus()
      inputRef.current?.select()
    } else if (mode === 'confirm-delete') {
      keepButtonRef.current?.focus()
    } else if (returnFocus.current) {
      // The row's buttons exist again only now that it is back in view mode.
      const target = returnFocus.current === 'rename' ? renameButtonRef.current : deleteButtonRef.current
      target?.focus()
      returnFocus.current = null
    }
  }, [mode])

  function back(focus: 'rename' | 'delete') {
    returnFocus.current = focus
    setError(null)
    setPending(false)
    setMode('view')
  }

  async function onRename(e: FormEvent) {
    e.preventDefault()
    const problem = validateTitle(draft)
    setError(problem)
    if (problem) return inputRef.current?.focus()
    if (draft.trim() === doc.title) return back('rename')
    setPending(true)
    try {
      const updated = await api.renameDocument(doc.id, draft.trim())
      back('rename')
      onRenamed(updated)
    } catch (err) {
      setError(describeError(err, 'rename'))
      setPending(false)
    }
  }

  async function onDelete() {
    setPending(true)
    setError(null)
    try {
      await api.deleteDocument(doc.id)
      onDeleted(doc)
    } catch (err) {
      setError(describeError(err, 'delete'))
      setPending(false)
    }
  }

  const owner = doc.owner === me.username ? 'You' : doc.owner

  return (
    <tr className={`doc-row doc-row--${mode}`}>
      <td className="doc-row__title" data-label="Title">
        {mode === 'rename' ? (
          <form className="doc-row__rename" onSubmit={onRename} noValidate aria-label={`Rename “${doc.title}”`}>
            <label className="visually-hidden" htmlFor={`${id}-title`}>
              New title
            </label>
            <input
              ref={inputRef}
              id={`${id}-title`}
              className="input"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => e.key === 'Escape' && back('rename')}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? `${id}-error` : undefined}
            />
            <button type="submit" className="button button--primary" disabled={pending}>
              {pending ? 'Saving…' : 'Save'}
            </button>
            <button type="button" className="button" onClick={() => back('rename')} disabled={pending}>
              Cancel
            </button>
          </form>
        ) : (
          <Link to={`/d/${doc.id}`} className="doc-row__link">
            {doc.title}
          </Link>
        )}
        {mode === 'confirm-delete' && (
          <div className="doc-row__confirm" role="group" aria-label={`Delete “${doc.title}”`}>
            <p>Delete this document? Everyone it is shared with loses it too. This can't be undone.</p>
            <div className="doc-row__confirm-actions">
              <button type="button" className="button button--danger" onClick={() => void onDelete()} disabled={pending}>
                {pending ? 'Deleting…' : 'Delete document'}
              </button>
              <button
                ref={keepButtonRef}
                type="button"
                className="button"
                onClick={() => back('delete')}
                disabled={pending}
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
      <td className="doc-row__meta" data-label="Owner">
        {owner}
      </td>
      <td className="doc-row__meta" data-label="Your role">
        {ROLE_LABEL[doc.role]}
      </td>
      <td className="doc-row__meta" data-label="Last edit">
        <time dateTime={doc.updatedAt} title={fullTime(doc.updatedAt)}>
          {relativeTime(doc.updatedAt)}
        </time>
      </td>
      <td className="doc-row__actions">
        {mode === 'view' && (
          <>
            {canRename && (
              <button
                ref={renameButtonRef}
                type="button"
                className="button button--quiet"
                aria-label={`Rename “${doc.title}”`}
                onClick={() => {
                  setDraft(doc.title)
                  setMode('rename')
                }}
              >
                Rename
              </button>
            )}
            {canDelete && (
              <button
                ref={deleteButtonRef}
                type="button"
                className="button button--quiet doc-row__delete"
                aria-label={`Delete “${doc.title}”`}
                onClick={() => setMode('confirm-delete')}
              >
                Delete
              </button>
            )}
          </>
        )}
      </td>
    </tr>
  )
}
