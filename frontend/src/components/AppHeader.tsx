import { useState, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { UnsyncedChangesError, useAuth, useUser } from '../auth/AuthContext'
import { describeError } from '../services/messages'
import './AppHeader.css'

/** The warning names at most this many documents, then "and N more". */
const MAX_LISTED_TITLES = 5
const MAX_TITLE_LENGTH = 80
/**
 * Control characters, line and paragraph separators, and the invisible
 * format characters that change how text reads: soft hyphen, Arabic letter
 * mark, zero-width characters, bidi embeddings, overrides and isolates,
 * word joiners and the byte order mark.
 */
const INVISIBLE = new RegExp(
  '[\\u0000-\\u001F\\u007F-\\u009F\\u00AD\\u061C\\u180E\\u200B-\\u200F\\u2028-\\u202E\\u2060-\\u206F\\uFEFF\\uFFF9-\\uFFFB]',
  'g',
)

/**
 * A document title as one line of plain text for the log out warning: control,
 * format (including bidi) and line/paragraph separator characters become
 * spaces, whitespace is collapsed and the result is shortened. Any user can
 * choose the title of a document they share, so it must not be able to change
 * how the warning reads.
 */
function plainTitle(title: string): string {
  const flat = title.replace(INVISIBLE, ' ').replace(/\s+/g, ' ').trim()
  const chars = Array.from(flat)
  if (chars.length === 0) return 'Untitled'
  return chars.length > MAX_TITLE_LENGTH ? `${chars.slice(0, MAX_TITLE_LENGTH - 1).join('')}…` : flat
}

/** Top bar: app name on the left, optional page controls, then the account. */
export function AppHeader({ children }: { children?: ReactNode }) {
  const user = useUser()
  const { logout } = useAuth()
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  /** Unsynced edits on this device: log out only if the person confirms deleting them. */
  const [confirmForce, setConfirmForce] = useState(false)
  /** Titles of the documents whose unsynced edits a forced log out would delete. */
  const [unsyncedTitles, setUnsyncedTitles] = useState<string[]>([])

  async function onLogout(force = false) {
    setError(null)
    setConfirmForce(false)
    setUnsyncedTitles([])
    setPending(true)
    try {
      await logout({ force })
    } catch (err) {
      if (err instanceof UnsyncedChangesError) {
        setError(
          err.titles.length > 0
            ? 'Logging out would delete changes that are not saved to the server yet, in these documents:'
            : 'Logging out would delete changes that are not saved to the server yet.',
        )
        setUnsyncedTitles(err.titles)
        setConfirmForce(true)
      } else {
        setError(`The copies on this device were removed, but the server session could not be ended. ${describeError(err, 'logout')}`)
      }
      setPending(false)
    }
  }

  return (
    <header className="app-header">
      <div className="app-header__bar">
        <Link to="/" className="app-header__brand">
          Collab editor
        </Link>
        <div className="app-header__page">{children}</div>
        <div className="app-header__account">
          <span className="app-header__user">
            <span className="visually-hidden">Signed in as </span>
            {user.username}
          </span>
          <button type="button" className="button" onClick={() => onLogout()} disabled={pending}>
            {pending ? 'Logging out…' : 'Log out'}
          </button>
        </div>
      </div>
      {error && (
        <div className="notice notice--error app-header__error" role="alert">
          <p className="app-header__error-text">{error}</p>
          {unsyncedTitles.length > 0 && (
            <ul className="app-header__titles" aria-label="Documents with unsaved changes">
              {unsyncedTitles.slice(0, MAX_LISTED_TITLES).map((title, i) => (
                <li key={i}>
                  <bdi>{plainTitle(title)}</bdi>
                </li>
              ))}
              {unsyncedTitles.length > MAX_LISTED_TITLES && (
                <li className="app-header__titles-more">and {unsyncedTitles.length - MAX_LISTED_TITLES} more</li>
              )}
            </ul>
          )}
          {confirmForce && (
            <p className="app-header__error-text">
              To keep them, open the document with a connection and wait for “Saved”.{' '}
              <button type="button" className="button button--danger" onClick={() => onLogout(true)} disabled={pending}>
                Delete them and log out
              </button>
            </p>
          )}
        </div>
      )}
    </header>
  )
}
