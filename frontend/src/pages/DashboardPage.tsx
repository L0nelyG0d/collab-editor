import { memo, useCallback, useEffect, useId, useRef, useState, type FormEvent, type RefObject } from 'react'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import { useUser } from '../auth/AuthContext'
import { validateTitle } from '../auth/validation'
import { AppHeader } from '../components/AppHeader'
import { appendPage, ShowMore, useShowMore } from '../components/ShowMore'
import { fullTime, relativeTime } from '../lib/time'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { DocumentInfo, DocumentPage, Role } from '../services/types'
import './DashboardPage.css'

type ListState =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  /**
   * `nextCursor` continues the list after the loaded pages; null when everything is shown. `seq` is the
   * load that filled the list: a newer load replaces it, so its next page is dropped (#206).
   */
  | { status: 'ready'; docs: DocumentInfo[]; query: string; nextCursor: string | null; seq: number }

/** Wait this long after the last keystroke before searching. */
const SEARCH_DELAY_MS = 250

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
  const searchRef = useRef<HTMLInputElement>(null)
  const searchId = useId()
  const [search, setSearch] = useState('')
  /** Only the newest request may fill the list (an older, slower search must not win). */
  const requestSeq = useRef(0)
  const tbodyRef = useRef<HTMLTableSectionElement>(null)
  /** The ready list as last rendered, for "Show more". */
  const listRef = useRef(list)
  useEffect(() => {
    listRef.current = list
  }, [list])

  const fetchMore = useCallback(async (): Promise<DocumentPage | null> => {
    const current = listRef.current
    if (current.status !== 'ready' || !current.nextCursor) return null
    // A search or reload started since this list was loaded, before or after the press: the list is on its
    // way out, and so is its next page.
    if (current.seq !== requestSeq.current) return null
    const page = await api.listDocuments({ ...(current.query ? { q: current.query } : {}), cursor: current.nextCursor })
    return current.seq === requestSeq.current ? page : null
  }, [api])
  const appendMore = useCallback((page: DocumentPage) => {
    setList((s) =>
      s.status === 'ready' ? { ...s, docs: sortNewestFirst(appendPage(s.docs, page.documents)), nextCursor: page.nextCursor } : s,
    )
  }, [])
  const refill = list.status === 'ready' && list.docs.length === 0 && list.nextCursor !== null
  const { more, showMore, announcement: moreAnnouncement, resetMore } = useShowMore(tbodyRef, fetchMore, appendMore, refill)

  // Closing the new-document form returns focus to the button that opened it.
  useEffect(() => {
    if (wasCreating.current && !creating) newButtonRef.current?.focus()
    wasCreating.current = creating
  }, [creating])

  const load = useCallback(
    async (query: string, quiet = false) => {
      const seq = ++requestSeq.current
      if (!quiet) setList({ status: 'loading' })
      resetMore()
      try {
        const q = query.trim()
        const page = await api.listDocuments(q ? { q } : {})
        if (seq === requestSeq.current) {
          setList({ status: 'ready', docs: sortNewestFirst(page.documents), query: q, nextCursor: page.nextCursor, seq })
          resetMore() // a press on the old list's button may have been dropped meanwhile
        }
      } catch (err) {
        if (seq === requestSeq.current) setList({ status: 'error', message: describeError(err, 'list') })
      }
    },
    [api, resetMore],
  )

  // The first load at once; searches once typing pauses, keeping the current list meanwhile.
  const firstLoad = useRef(true)
  useEffect(() => {
    if (firstLoad.current) {
      firstLoad.current = false
      void load(search)
      return
    }
    const timer = setTimeout(() => void load(search, true), SEARCH_DELAY_MS)
    return () => clearTimeout(timer)
  }, [load, search])

  function clearSearch() {
    setSearch('')
    searchRef.current?.focus()
  }

  // Stable, so that renaming or removing one row leaves the other (memoised) rows alone (#359).
  const replaceDoc = useCallback(
    (doc: DocumentInfo) =>
      setList((s) => (s.status === 'ready' ? { ...s, docs: sortNewestFirst(s.docs.map((d) => (d.id === doc.id ? doc : d))) } : s)),
    [],
  )

  const removeDoc = useCallback((doc: DocumentInfo) => {
    setList((s) => (s.status === 'ready' ? { ...s, docs: s.docs.filter((d) => d.id !== doc.id) } : s))
    setAnnouncement(`Moved “${doc.title}” to the trash.`)
    headingRef.current?.focus()
  }, [])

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

          <div className="dashboard__tools">
            <div className="dashboard__search" role="search">
              <label className="visually-hidden" htmlFor={`${searchId}-search`}>
                Search documents
              </label>
              <input
                ref={searchRef}
                id={`${searchId}-search`}
                type="search"
                className="input"
                placeholder="Search by title"
                maxLength={100}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
            </div>
            <Link to="/trash" className="dashboard__trash-link">
              Trash
            </Link>
          </div>

          <p className="visually-hidden" role="status">
            {announcement}
          </p>
          <p className="visually-hidden" role="status">
            {moreAnnouncement}
          </p>

          {list.status === 'loading' && <p className="dashboard__quiet">Loading documents…</p>}

          {list.status === 'error' && (
            <div className="notice notice--error" role="alert">
              <p className="dashboard__error-text">{list.message}</p>
              <button type="button" className="button" onClick={() => void load(search)}>
                Try again
              </button>
            </div>
          )}

          {list.status === 'ready' && (
            <ReadyList
              list={list}
              tbodyRef={tbodyRef}
              creating={creating}
              onClearSearch={clearSearch}
              onCreate={() => setCreating(true)}
              onRenamed={replaceDoc}
              onDeleted={removeDoc}
            />
          )}

          {list.status === 'ready' && list.nextCursor && <ShowMore more={more} onMore={() => void showMore()} />}
        </div>
      </main>
    </div>
  )
}

/** The loaded list: a table, or what to do when it is empty. */
function ReadyList({
  list,
  tbodyRef,
  creating,
  onClearSearch,
  onCreate,
  onRenamed,
  onDeleted,
}: {
  list: Extract<ListState, { status: 'ready' }>
  tbodyRef: RefObject<HTMLTableSectionElement | null>
  creating: boolean
  onClearSearch: () => void
  onCreate: () => void
  onRenamed: (doc: DocumentInfo) => void
  onDeleted: (doc: DocumentInfo) => void
}) {
  return (
    <>
      {list.docs.length === 0 && !list.nextCursor && list.query && (
        <div className="dashboard__empty">
          <p>No documents match “{list.query}”.</p>
          <button type="button" className="button" onClick={onClearSearch}>
            Clear search
          </button>
        </div>
      )}

      {list.docs.length === 0 && !list.nextCursor && !list.query && !creating && (
        <div className="dashboard__empty">
          <p>No documents yet. Start the first one and invite people to write in it with you.</p>
          <button type="button" className="button button--primary" onClick={onCreate}>
            New document
          </button>
        </div>
      )}

      {list.docs.length > 0 && (
        <table className="doc-table">
          <caption className="visually-hidden">
            {list.query ? `Documents matching “${list.query}”` : 'Your documents'}, most recently edited first
          </caption>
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
          <tbody ref={tbodyRef}>
            {list.docs.map((doc) => (
              <DocumentRow key={doc.id} doc={doc} onRenamed={onRenamed} onDeleted={onDeleted} />
            ))}
          </tbody>
        </table>
      )}
    </>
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

/**
 * Memoised: a change to the list (a row renamed, removed or appended) draws only the rows it changes, not
 * every row on the page again (#359).
 */
const DocumentRow = memo(function DocumentRow({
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
  const navigate = useNavigate()
  const id = useId()
  const [mode, setMode] = useState<RowMode>('view')
  const [copying, setCopying] = useState(false)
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

  async function onCopy() {
    setCopying(true)
    setError(null)
    try {
      const copy = await api.duplicateDocument(doc.id)
      navigate(`/d/${copy.id}`)
    } catch (err) {
      setError(describeError(err, 'copy'))
      setCopying(false)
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
          <div className="doc-row__confirm" role="group" aria-label={`Move “${doc.title}” to the trash`}>
            <p>
              Move this document to the trash? Everyone it is shared with loses access until you restore it. It is
              deleted for good after 30 days.
            </p>
            <div className="doc-row__confirm-actions">
              <button type="button" className="button button--danger" onClick={() => void onDelete()} disabled={pending}>
                {pending ? 'Moving…' : 'Move to trash'}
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
            <button
              type="button"
              className="button button--quiet"
              aria-label={`Make a copy of “${doc.title}”`}
              onClick={() => void onCopy()}
              disabled={copying}
            >
              {copying ? 'Copying…' : 'Make a copy'}
            </button>
            {canDelete && (
              <button
                ref={deleteButtonRef}
                type="button"
                className="button button--quiet doc-row__delete"
                aria-label={`Move “${doc.title}” to the trash`}
                onClick={() => setMode('confirm-delete')}
              >
                Move to trash
              </button>
            )}
          </>
        )}
      </td>
    </tr>
  )
})
