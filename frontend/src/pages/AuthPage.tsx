import { useId, useRef, useState, type FormEvent, type RefObject } from 'react'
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
  const navState = location.state as { expired?: boolean; logoutPending?: boolean } | null
  const expired = navState?.expired === true
  const logoutPending = navState?.logoutPending === true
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
  const submitLabel = submitText(isLogin, pending)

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

        {logoutPending && !formError && (
          <p className="notice" role="status">
            You are logged out on this device. The server ends the session when the connection is back.
          </p>
        )}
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
          <AuthField
            id={`${id}-username`}
            name="username"
            label="Username"
            hint={isLogin ? null : '3 to 32 lowercase letters, digits, “-” or “_”.'}
            error={fieldErrors.username}
            inputRef={usernameRef}
            value={username}
            onChange={setUsername}
            autoComplete="username"
            autoCapitalize="none"
            spellCheck={false}
          />

          <AuthField
            id={`${id}-password`}
            name="password"
            label="Password"
            hint={isLogin ? null : 'At least 8 characters.'}
            error={fieldErrors.password}
            inputRef={passwordRef}
            value={password}
            onChange={setPassword}
            type="password"
            autoComplete={isLogin ? 'current-password' : 'new-password'}
          />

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

function submitText(isLogin: boolean, pending: boolean): string {
  if (isLogin) return pending ? 'Logging in…' : 'Log in'
  return pending ? 'Creating account…' : 'Create account'
}

/** A labelled input with an optional hint and its error, linked for screen readers. */
function AuthField(props: {
  id: string
  name: string
  label: string
  hint: string | null
  error: string | undefined
  inputRef: RefObject<HTMLInputElement | null>
  value: string
  onChange: (value: string) => void
  type?: string
  autoComplete: string
  autoCapitalize?: string
  spellCheck?: boolean
}) {
  const { id, hint, error } = props
  const describedBy = [hint && `${id}-hint`, error && `${id}-error`].filter(Boolean).join(' ') || undefined
  return (
    <div className="field">
      <label htmlFor={id}>{props.label}</label>
      {hint && (
        <p className="field__hint" id={`${id}-hint`}>
          {hint}
        </p>
      )}
      <input
        ref={props.inputRef}
        id={id}
        name={props.name}
        type={props.type}
        autoComplete={props.autoComplete}
        autoCapitalize={props.autoCapitalize}
        spellCheck={props.spellCheck}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
        aria-invalid={error ? true : undefined}
        aria-describedby={describedBy}
      />
      {error && (
        <p className="field__error" id={`${id}-error`}>
          {error}
        </p>
      )}
    </div>
  )
}
