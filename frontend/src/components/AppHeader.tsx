import { useState, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { UnsyncedChangesError, useAuth, useUser } from '../auth/AuthContext'
import { describeError } from '../services/messages'
import './AppHeader.css'

/** Top bar: app name on the left, optional page controls, then the account. */
export function AppHeader({ children }: { children?: ReactNode }) {
  const user = useUser()
  const { logout } = useAuth()
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  /** Unsynced edits on this device: log out only if the person confirms deleting them. */
  const [confirmForce, setConfirmForce] = useState(false)

  async function onLogout(force = false) {
    setError(null)
    setConfirmForce(false)
    setPending(true)
    try {
      await logout({ force })
    } catch (err) {
      if (err instanceof UnsyncedChangesError) {
        setError(
          `Logging out would delete changes that are not saved to the server yet${
            err.titles.length > 0 ? `, in ${err.titles.map((t) => `“${t}”`).join(', ')}` : ''
          }. To keep them, open the document with a connection and wait for “Saved”.`,
        )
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
        <p className="notice notice--error app-header__error" role="alert">
          {error}
          {confirmForce && (
            <>
              {' '}
              <button type="button" className="button button--danger" onClick={() => onLogout(true)} disabled={pending}>
                Delete them and log out
              </button>
            </>
          )}
        </p>
      )}
    </header>
  )
}
