import { useId, useRef, useState, type FormEvent } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { useAuth } from '../auth/AuthContext'
import { validatePassword, validateUsername } from '../auth/validation'
import { InkSheet } from '../components/InkSheet'
import { describeError } from '../services/messages'
import './AuthPage.css'

type Mode = 'login' | 'register'

interface FieldErrors {
  username?: string
  password?: string
}

export function AuthPage({ mode }: { mode: Mode }) {
  const { login, register } = useAuth()
  const location = useLocation()
  const expired = (location.state as { expired?: boolean } | null)?.expired === true
  const isLogin = mode === 'login'

  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [formError, setFormError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)

  const usernameRef = useRef<HTMLInputElement>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const id = useId()

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    setFormError(null)

    // On log in only check presence: old accounts may predate a rule change.
    const errors: FieldErrors = isLogin
      ? {
          username: username ? undefined : 'Enter your username.',
          password: password ? undefined : 'Enter your password.',
        }
      : { username: validateUsername(username) ?? undefined, password: validatePassword(password) ?? undefined }
    setFieldErrors(errors)
    if (errors.username) return usernameRef.current?.focus()
    if (errors.password) return passwordRef.current?.focus()

    setPending(true)
    try {
      await (isLogin ? login : register)({ username, password })
      // AuthPage unmounts: the route guard redirects to the dashboard.
    } catch (err) {
      setFormError(describeError(err, mode))
      setPending(false)
    }
  }

  const heading = isLogin ? 'Log in' : 'Create an account'
  const submitLabel = isLogin ? (pending ? 'Logging in…' : 'Log in') : pending ? 'Creating account…' : 'Create account'

  return (
    <div className="auth">
      <main className="auth__form-col">
        <p className="auth__brand">Collab editor</p>
        <h1 className="auth__title">{heading}</h1>
        <p className="auth__lede">
          {isLogin
            ? 'Pick up where you and your co-writers left off.'
            : 'Write documents together, each of you in your own ink.'}
        </p>

        {expired && !formError && (
          <p className="notice" role="status">
            Your session has ended. Log in again to continue.
          </p>
        )}
        {formError && (
          <p className="notice notice--error" role="alert">
            {formError}
          </p>
        )}

        <form className="auth__form" onSubmit={onSubmit} noValidate aria-busy={pending}>
          <div className="field">
            <label htmlFor={`${id}-username`}>Username</label>
            {!isLogin && (
              <p className="field__hint" id={`${id}-username-hint`}>
                3 to 32 lowercase letters, digits, “-” or “_”.
              </p>
            )}
            <input
              ref={usernameRef}
              id={`${id}-username`}
              name="username"
              autoComplete="username"
              autoCapitalize="none"
              spellCheck={false}
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              aria-invalid={fieldErrors.username ? true : undefined}
              aria-describedby={
                [!isLogin && `${id}-username-hint`, fieldErrors.username && `${id}-username-error`]
                  .filter(Boolean)
                  .join(' ') || undefined
              }
            />
            {fieldErrors.username && (
              <p className="field__error" id={`${id}-username-error`}>
                {fieldErrors.username}
              </p>
            )}
          </div>

          <div className="field">
            <label htmlFor={`${id}-password`}>Password</label>
            {!isLogin && (
              <p className="field__hint" id={`${id}-password-hint`}>
                At least 8 characters.
              </p>
            )}
            <input
              ref={passwordRef}
              id={`${id}-password`}
              name="password"
              type="password"
              autoComplete={isLogin ? 'current-password' : 'new-password'}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              aria-invalid={fieldErrors.password ? true : undefined}
              aria-describedby={
                [!isLogin && `${id}-password-hint`, fieldErrors.password && `${id}-password-error`]
                  .filter(Boolean)
                  .join(' ') || undefined
              }
            />
            {fieldErrors.password && (
              <p className="field__error" id={`${id}-password-error`}>
                {fieldErrors.password}
              </p>
            )}
          </div>

          <button className="button button--primary auth__submit" type="submit" disabled={pending}>
            {submitLabel}
          </button>
        </form>

        <p className="auth__switch">
          {isLogin ? (
            <>
              New here? <Link to="/register">Create an account</Link>
            </>
          ) : (
            <>
              Already have an account? <Link to="/login">Log in</Link>
            </>
          )}
        </p>
      </main>
      <aside className="auth__sheet-col">
        <InkSheet />
      </aside>
    </div>
  )
}
