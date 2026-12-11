import { useCallback, useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { validateUsername } from '../auth/validation'
import { Dialog } from '../components/Dialog'
import { ApiError } from '../services/http'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { AccessRequest, DocumentInfo, LinkRole, Member, MemberRole } from '../services/types'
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
  onDocChange,
}: {
  doc: DocumentInfo
  me: string
  onClose: () => void
  onLeft: () => void
  /** General access or ownership changed: the document as the caller now sees it. */
  onDocChange?: (doc: DocumentInfo) => void
}) {
  const api = useApi()
  const isOwner = doc.role === 'owner'
  const [members, setMembers] = useState<Member[] | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [notice, setNotice] = useState('')
  const [requests, setRequests] = useState<AccessRequest[]>([])
  const [confirmOwner, setConfirmOwner] = useState<string | null>(null)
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

  // Pending requests are the owner's to see.
  useEffect(() => {
    if (!isOwner) return
    api.listAccessRequests(doc.id).then(setRequests, () => setRequests([]))
  }, [api, doc.id, isOwner])

  const isMember = !!members?.some((m) => m.username === me)

  /** Put a new or changed member in the list (owner stays first); without a list yet, fetch it instead. */
  function addMember(m: Member) {
    if (!members) {
      void load()
      return
    }
    setMembers((list) => {
      if (!list) return list
      const [owner, ...others] = list.filter((x) => x.username !== m.username)
      return [owner, ...[...others, m].sort((a, b) => a.username.localeCompare(b.username))]
    })
  }

  async function approve(username: string, role: MemberRole) {
    setError(null)
    try {
      const m = await api.approveAccessRequest(doc.id, username, role)
      setRequests((list) => list.filter((r) => r.username !== username))
      addMember(m)
      setNotice(granted(username, role))
    } catch (err) {
      setError(describeError(err, 'share'))
    }
  }

  async function deny(username: string) {
    setError(null)
    try {
      await api.denyAccessRequest(doc.id, username)
      setRequests((list) => list.filter((r) => r.username !== username))
      setNotice(`Denied ${username}'s request.`)
    } catch (err) {
      setError(describeError(err, 'share'))
    }
  }

  async function makeOwner(username: string) {
    setError(null)
    try {
      const fresh = await api.transferOwnership(doc.id, username)
      setConfirmOwner(null)
      setRequests([])
      setNotice(`${username} is now the owner. You are an editor.`)
      onDocChange?.(fresh)
      void load()
    } catch (err) {
      setError(describeError(err, 'share'))
    }
  }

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
            addMember(m)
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

      <GeneralAccess
        doc={doc}
        onChange={onDocChange}
        onNotice={setNotice}
        onError={setError}
      />

      <LinkAccessNote doc={doc} isMember={isMember} loaded={members !== null} />

      {isOwner && requests.length > 0 && (
        <>
          <h3 className="share__heading">Requests for access</h3>
          <ul className="share__list" aria-label="Requests for access">
            {requests.map((r) => (
              <RequestRow key={r.username} request={r} onApprove={approve} onDeny={deny} />
            ))}
          </ul>
        </>
      )}

      <MemberList
        members={members}
        loadError={loadError}
        onRetry={() => void load()}
        renderMember={(m) => (
        <li key={m.username} className="share__person">
          <span className="share__name">
            {m.username}
            {m.username === me && <span className="share__you"> (you)</span>}
            {m.addedAt && (
              <span className="share__added">
                {m.addedBy ? `Added by ${m.addedBy} on ${shortDate(m.addedAt)}` : `Added on ${shortDate(m.addedAt)}`}
              </span>
            )}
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
              <button
                type="button"
                className="button button--quiet"
                aria-label={`Make ${m.username} the owner`}
                onClick={() => setConfirmOwner(m.username)}
              >
                Make owner
              </button>
            </span>
          ) : (
            <span className="share__role">{ROLE_LABEL[m.role]}</span>
          )}
        </li>
        )}
      />

      {isOwner && confirmOwner && (
        <ConfirmOwner username={confirmOwner} onConfirm={() => void makeOwner(confirmOwner)} onCancel={() => setConfirmOwner(null)} />
      )}

      {/* Link visitors are not members, so there is nothing to leave. */}
      {!isOwner && isMember && <LeaveControl doc={doc} me={me} buttonRef={leaveRef} onLeft={onLeft} onError={setError} />}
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

function shortDate(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleDateString('en', { day: 'numeric', month: 'short', year: 'numeric' })
}

/** Restricted, or anyone signed in with the link (as viewer or editor); plus the link itself. */
function GeneralAccess({
  doc,
  onChange,
  onNotice,
  onError,
}: {
  doc: DocumentInfo
  onChange?: (doc: DocumentInfo) => void
  onNotice: (text: string) => void
  onError: (text: string | null) => void
}) {
  const api = useApi()
  const id = useId()
  const isOwner = doc.role === 'owner'
  const linkRole = doc.linkRole ?? null
  const url = `${window.location.origin}/d/${doc.id}`
  const [pending, setPending] = useState(false)
  const [manualCopy, setManualCopy] = useState(false)

  async function set(role: LinkRole | 'none') {
    setPending(true)
    onError(null)
    try {
      onChange?.(await api.setLinkAccess(doc.id, role))
    } catch (err) {
      onError(describeError(err, 'share'))
    } finally {
      setPending(false)
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(url)
      onNotice('Link copied.')
    } catch {
      // No clipboard permission: show the link to copy by hand.
      setManualCopy(true)
    }
  }

  const summary = linkRole
    ? `Anyone signed in with the link can ${linkRole === 'editor' ? 'edit' : 'view'}.`
    : 'Only people with access can open it.'

  return (
    <div className="share__general" role="group" aria-label="General access">
      <h3 className="share__heading">General access</h3>
      {isOwner ? (
        <div className="share__general-controls">
          <label className="visually-hidden" htmlFor={`${id}-who`}>
            Who can open it
          </label>
          <select
            id={`${id}-who`}
            className="share__select"
            value={linkRole ? 'link' : 'restricted'}
            disabled={pending}
            onChange={(e) => void set(e.target.value === 'link' ? 'viewer' : 'none')}
          >
            <option value="restricted">Restricted</option>
            <option value="link">Anyone with the link</option>
          </select>
          {linkRole && (
            <>
              <label className="visually-hidden" htmlFor={`${id}-role`}>
                Link role
              </label>
              <select
                id={`${id}-role`}
                className="share__select"
                value={linkRole}
                disabled={pending}
                onChange={(e) => void set(e.target.value as LinkRole)}
              >
                <option value="viewer">Viewer</option>
                <option value="editor">Editor</option>
              </select>
            </>
          )}
        </div>
      ) : null}
      <p className="share__summary">{summary}</p>
      <button type="button" className="button" onClick={() => void copy()}>
        Copy link
      </button>
      {manualCopy && (
        <p className="share__manual">
          <label htmlFor={`${id}-url`}>Copy this link</label>
          <input id={`${id}-url`} className="input" readOnly value={url} onFocus={(e) => e.currentTarget.select()} autoFocus />
        </p>
      )}
    </div>
  )
}

function RequestRow({
  request,
  onApprove,
  onDeny,
}: {
  request: AccessRequest
  onApprove: (username: string, role: MemberRole) => void
  onDeny: (username: string) => void
}) {
  const [role, setRole] = useState<MemberRole>('viewer')
  const id = useId()
  return (
    <li className="share__person">
      <span className="share__name">
        {request.username}
        <span className="share__added">Asked on {shortDate(request.requestedAt)}</span>
      </span>
      <span className="share__controls">
        <label className="visually-hidden" htmlFor={id}>
          Role for {request.username}
        </label>
        <select id={id} className="share__select" value={role} onChange={(e) => setRole(e.target.value as MemberRole)}>
          <option value="viewer">Viewer</option>
          <option value="editor">Editor</option>
        </select>
        <button type="button" className="button button--quiet" aria-label={`Approve ${request.username}`} onClick={() => onApprove(request.username, role)}>
          Approve
        </button>
        <button type="button" className="button button--quiet doc-row__delete" aria-label={`Deny ${request.username}`} onClick={() => onDeny(request.username)}>
          Deny
        </button>
      </span>
    </li>
  )
}

function ConfirmOwner({ username, onConfirm, onCancel }: { username: string; onConfirm: () => void; onCancel: () => void }) {
  const keep = useRef<HTMLButtonElement>(null)
  useEffect(() => keep.current?.focus(), [])
  return (
    <div className="doc-row__confirm share__confirm" role="group" aria-label={`Make ${username} the owner`}>
      <p>
        {username} becomes the owner. You become an editor: you can no longer share, transfer or delete this document.
      </p>
      <div className="doc-row__confirm-actions">
        <button type="button" className="button button--danger" onClick={onConfirm}>
          Make owner
        </button>
        <button ref={keep} type="button" className="button" onClick={onCancel}>
          Keep ownership
        </button>
      </div>
    </div>
  )
}

/** Shown to someone who reaches the document only through its link. */
function LinkAccessNote({ doc, isMember, loaded }: { doc: DocumentInfo; isMember: boolean; loaded: boolean }) {
  if (!doc.viaLink || isMember || !loaded) return null
  return (
    <p className="share__via-link">
      You can {doc.role === 'editor' ? 'edit' : 'view'} this document through its link. You are not on the list of
      people with access.
    </p>
  )
}

/** The people with access, or why they are not shown yet. */
function MemberList({
  members,
  loadError,
  onRetry,
  renderMember,
}: {
  members: Member[] | null
  loadError: string | null
  onRetry: () => void
  renderMember: (m: Member) => ReactNode
}) {
  return (
    <>
      {loadError && (
        <div className="notice notice--error" role="alert">
          <p className="share__load-error">{loadError}</p>
          <button type="button" className="button" onClick={onRetry}>
            Try again
          </button>
        </div>
      )}
      {!members && !loadError && <p className="share__quiet">Loading people…</p>}
      {members && (
        <ul className="share__list" aria-label="People with access">
          {members.map(renderMember)}
        </ul>
      )}
    </>
  )
}
