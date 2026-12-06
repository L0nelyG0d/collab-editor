import { useCallback, useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { validateUsername } from '../auth/validation'
import { Dialog } from '../components/Dialog'
import { ApiError } from '../services/http'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { DocumentInfo, Member, MemberRole } from '../services/types'
import './ShareDialog.css'

const ROLE_LABEL = { owner: 'Owner', editor: 'Editor', viewer: 'Viewer' } as const

function granted(username: string, role: MemberRole) {
  return role === 'editor' ? `${username} can now edit this document.` : `${username} can now read this document.`
}

/**
 * Who has access to a document. The owner invites people, changes their
 * role and removes them; everyone else sees the list and can leave.
 */
export function ShareDialog({
  doc,
  me,
  onClose,
  onLeft,
}: {
  doc: DocumentInfo
  me: string
  onClose: () => void
  onLeft: () => void
}) {
  const api = useApi()
  const isOwner = doc.role === 'owner'
  const [members, setMembers] = useState<Member[] | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState('')
  const usernameRef = useRef<HTMLInputElement>(null)
  const leaveRef = useRef<HTMLButtonElement>(null)

  const load = useCallback(async () => {
    setLoadError(null)
    try {
      setMembers(await api.listMembers(doc.id))
    } catch (err) {
      setLoadError(describeError(err, 'open'))
    }
  }, [api, doc.id])

  useEffect(() => {
    void load()
  }, [load])

  async function changeRole(username: string, role: MemberRole) {
    setError(null)
    try {
      const m = await api.setMember(doc.id, username, role)
      setMembers((list) => list && list.map((x) => (x.username === m.username ? { ...x, role: m.role } : x)))
      setNotice(granted(username, role))
    } catch (err) {
      setError(describeError(err, 'share'))
    }
  }

  async function remove(username: string) {
    setError(null)
    try {
      await api.removeMember(doc.id, username)
      setMembers((list) => list && list.filter((x) => x.username !== username))
      setNotice(`Removed ${username}.`)
      usernameRef.current?.focus()
    } catch (err) {
      setError(describeError(err, 'share'))
    }
  }

  return (
    <Dialog title={`Who has access to “${doc.title}”`} onClose={onClose} initialFocus={isOwner ? usernameRef : leaveRef}>
      {isOwner && (
        <InviteForm
          doc={doc}
          inputRef={usernameRef}
          onInvited={(m) => {
            setMembers((list) => {
              const rest = (list ?? []).filter((x) => x.username !== m.username)
              const [owner, ...others] = rest
              return [owner, ...[...others, m].sort((a, b) => a.username.localeCompare(b.username))]
            })
            setNotice(granted(m.username, m.role as MemberRole))
            setError(null)
          }}
          onError={setError}
        />
      )}

      {error && (
        <p className="field__error share__error" role="alert">
          {error}
        </p>
      )}
      <p className="visually-hidden" role="status">
        {notice}
      </p>

      {loadError && (
        <div className="notice notice--error" role="alert">
          <p className="share__load-error">{loadError}</p>
          <button type="button" className="button" onClick={() => void load()}>
            Try again
          </button>
        </div>
      )}
      {!members && !loadError && <p className="share__quiet">Loading people…</p>}

      {members && (
        <ul className="share__list" aria-label="People with access">
          {members.map((m) => (
            <li key={m.username} className="share__person">
              <span className="share__name">
                {m.username}
                {m.username === me && <span className="share__you"> (you)</span>}
              </span>
              {isOwner && m.role !== 'owner' ? (
                <span className="share__controls">
                  <label className="visually-hidden" htmlFor={`role-${m.username}`}>
                    Role of {m.username}
                  </label>
                  <select
                    id={`role-${m.username}`}
                    className="share__select"
                    value={m.role}
                    onChange={(e) => void changeRole(m.username, e.target.value as MemberRole)}
                  >
                    <option value="editor">Editor</option>
                    <option value="viewer">Viewer</option>
                  </select>
                  <button
                    type="button"
                    className="button button--quiet doc-row__delete"
                    aria-label={`Remove ${m.username}`}
                    onClick={() => void remove(m.username)}
                  >
                    Remove
                  </button>
                </span>
              ) : (
                <span className="share__role">{ROLE_LABEL[m.role]}</span>
              )}
            </li>
          ))}
        </ul>
      )}

      {!isOwner && <LeaveControl doc={doc} me={me} buttonRef={leaveRef} onLeft={onLeft} onError={setError} />}
    </Dialog>
  )
}

function InviteForm({
  doc,
  inputRef,
  onInvited,
  onError,
}: {
  doc: DocumentInfo
  inputRef: React.RefObject<HTMLInputElement | null>
  onInvited: (m: Member) => void
  onError: (message: string) => void
}) {
  const api = useApi()
  const id = useId()
  const [username, setUsername] = useState('')
  const [role, setRole] = useState<MemberRole>('editor')
  const [pending, setPending] = useState(false)

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    const name = username.trim()
    const problem =
      validateUsername(name) ?? (name === doc.owner ? `${name} owns this document and already has full access.` : null)
    if (problem) {
      onError(problem)
      inputRef.current?.focus()
      return
    }
    setPending(true)
    try {
      onInvited(await api.setMember(doc.id, name, role))
      setUsername('')
    } catch (err) {
      onError(
        err instanceof ApiError && err.status === 404
          ? `No account is called “${name}”. Check the spelling.`
          : describeError(err, 'share'),
      )
    } finally {
      setPending(false)
      inputRef.current?.focus()
    }
  }

  return (
    <form className="share__invite" onSubmit={onSubmit} noValidate aria-label="Invite someone">
      <div className="field share__field">
        <label htmlFor={`${id}-user`}>Username</label>
        <input
          ref={inputRef}
          id={`${id}-user`}
          value={username}
          autoCapitalize="none"
          spellCheck={false}
          autoComplete="off"
          onChange={(e) => setUsername(e.target.value)}
        />
      </div>
      <div className="field share__role-field">
        <label htmlFor={`${id}-role`}>Role</label>
        <select id={`${id}-role`} className="share__select" value={role} onChange={(e) => setRole(e.target.value as MemberRole)}>
          <option value="editor">Editor</option>
          <option value="viewer">Viewer</option>
        </select>
      </div>
      <button type="submit" className="button button--primary share__submit" disabled={pending}>
        {pending ? 'Inviting…' : 'Invite'}
      </button>
    </form>
  )
}

function LeaveControl({
  doc,
  me,
  buttonRef,
  onLeft,
  onError,
}: {
  doc: DocumentInfo
  me: string
  buttonRef: React.RefObject<HTMLButtonElement | null>
  onLeft: () => void
  onError: (message: string) => void
}) {
  const api = useApi()
  const [confirming, setConfirming] = useState(false)
  const [pending, setPending] = useState(false)
  const stayRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (confirming) stayRef.current?.focus()
  }, [confirming])

  async function leave() {
    setPending(true)
    try {
      await api.removeMember(doc.id, me)
      onLeft()
    } catch (err) {
      onError(describeError(err, 'share'))
      setPending(false)
    }
  }

  if (!confirming) {
    return (
      <button ref={buttonRef} type="button" className="button share__leave" onClick={() => setConfirming(true)}>
        Leave this document
      </button>
    )
  }
  return (
    <div className="doc-row__confirm share__confirm" role="group" aria-label={`Leave “${doc.title}”`}>
      <p>Leave “{doc.title}”? To come back, the owner has to invite you again.</p>
      <div className="doc-row__confirm-actions">
        <button type="button" className="button button--danger" onClick={() => void leave()} disabled={pending}>
          {pending ? 'Leaving…' : 'Leave'}
        </button>
        <button ref={stayRef} type="button" className="button" onClick={() => setConfirming(false)} disabled={pending}>
          Stay
        </button>
      </div>
    </div>
  )
}
