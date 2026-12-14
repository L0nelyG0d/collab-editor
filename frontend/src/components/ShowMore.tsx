import { useCallback, useEffect, useRef, useState, type RefObject } from 'react'
import { describeError } from '../services/messages'
import type { DocumentInfo, DocumentPage } from '../services/types'

type MoreState = { status: 'idle' } | { status: 'loading' } | { status: 'error'; message: string }

/** Adds a page to a list, skipping any document it already shows. */
export function appendPage(docs: DocumentInfo[], page: DocumentInfo[]): DocumentInfo[] {
  const seen = new Set(docs.map((d) => d.id))
  return [...docs, ...page.filter((d) => !seen.has(d.id))]
}

/**
 * Loads the next page of a paged list (#179) and moves focus to the first row it added, so a keyboard user
 * lands on the new rows even when the button goes away on the last page.
 *
 * `fetchMore` returns the next page, or null when the list changed meanwhile and the page must be dropped;
 * `append` adds the page's documents after the rows already shown. `refill` is true while every loaded row
 * has been removed and more pages remain: the next page then loads by itself, without moving focus, so the
 * list never looks empty while it is not (#209).
 */
export function useShowMore(
  tbodyRef: RefObject<HTMLTableSectionElement | null>,
  fetchMore: () => Promise<DocumentPage | null>,
  append: (page: DocumentPage) => void,
  refill: boolean,
) {
  const [more, setMore] = useState<MoreState>({ status: 'idle' })
  const focusRow = useRef<number | null>(null)
  const [announcement, setAnnouncement] = useState('')

  const showMore = useCallback(async (moveFocus = true) => {
    setMore({ status: 'loading' })
    try {
      const page = await fetchMore()
      // Dropped: a newer load replaces the list, and resets this state when it lands.
      if (!page) return
      // The new rows follow the ones shown now (they sort after them); with none shown there is no table yet.
      focusRow.current = moveFocus ? (tbodyRef.current?.rows.length ?? 0) : null
      append(page)
      setAnnouncement(
        page.documents.length === 1 ? 'Showing 1 more document.' : `Showing ${page.documents.length} more documents.`,
      )
      setMore({ status: 'idle' })
    } catch (err) {
      setMore({ status: 'error', message: describeError(err, 'list') })
    }
  }, [fetchMore, append, tbodyRef])

  useEffect(() => {
    if (focusRow.current === null) return
    const row = tbodyRef.current?.rows[focusRow.current]
    focusRow.current = null
    row?.querySelector<HTMLElement>('a, button')?.focus()
  })

  useEffect(() => {
    if (refill && more.status === 'idle') void showMore(false)
  }, [refill, more.status, showMore])

  return { more, showMore, announcement, resetMore: useCallback(() => setMore({ status: 'idle' }), []) }
}

/** The "Show more" button under a paged list, with the error of a failed attempt. */
export function ShowMore({ more, onMore }: { more: MoreState; onMore: () => void }) {
  return (
    <div className="show-more">
      {more.status === 'error' && (
        <p className="field__error" role="alert">
          {more.message}
        </p>
      )}
      <button type="button" className="button" onClick={onMore} disabled={more.status === 'loading'}>
        {more.status === 'loading' ? 'Loading…' : more.status === 'error' ? 'Try again' : 'Show more'}
      </button>
    </div>
  )
}
