import { cancelDrains } from '../collab/drainingSessions'
import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useAuth, useUser } from '../auth/AuthContext'
import { inkFor, type AwarenessUser } from '../collab/inks'
import { useCollabSession, usePeers, useProviderState } from '../collab/useCollab'
import { AppHeader } from '../components/AppHeader'
import { CollabEditor } from '../editor/CollabEditor'
import { People } from '../editor/People'
import { ShareDialog } from '../editor/ShareDialog'
import { VersionPreview } from '../editor/VersionPreview'
import { VersionsPanel } from '../editor/VersionsPanel'
import { CommentsPanel } from '../editor/CommentsPanel'
import { docToHtml, docToMarkdown, downloadFile, exportFileName } from '../editor/exportDoc'
import { FileMenu } from '../editor/FileMenu'
import type { Editor } from '@tiptap/react'
import { beforeRestoringName, docFromState, encodeDocState, restoreBody } from '../collab/versions'
import { BODY_FIELD } from '../editor/CollabEditor'
import type { VersionWithState } from '../services/types'
import '../editor/SidePanel.css'
import { SyncStatusLine } from '../editor/SyncStatusLine'
import { offlineProfile } from '../lib/offlineProfile'
import { ApiError } from '../services/http'
import { describeError } from '../services/messages'
import { useServices } from '../services/ServicesContext'
import type { DocumentInfo } from '../services/types'
import './EditorPage.css'

/** Dashboard notice after leaving a document we can no longer open. */
interface LeaveNotice {
  notice: string
}

export function EditorPage() {
  const { id = '' } = useParams()
  const { api, localStore } = useServices()
  const me = useUser()
  const navigate = useNavigate()
  const [doc, setDoc] = useState<DocumentInfo | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  /** 404 on open: no role here (or no such document; the API never tells them apart). */
  const [noAccess, setNoAccess] = useState(false)
  const [accessError, setAccessError] = useState(false)
  const [sharing, setSharing] = useState(false)
  const [panel, setPanel] = useState<Panel | null>(null)
  const [editor, setEditor] = useState<Editor | null>(null)
  const [incompatible, setIncompatible] = useState(false)
  const [preview, setPreview] = useState<VersionWithState | null>(null)
  const [pageNotice, setPageNotice] = useState<{ text: string; error: boolean } | null>(null)
  const [copying, setCopying] = useState(false)

  const leave = useCallback(
    (notice: string) => navigate('/', { replace: true, state: { notice } satisfies LeaveNotice }),
    [navigate],
  )
  /** Access is gone (deleted, removed, left): drop this device's copy, then go. */
  const loseAccess = useCallback(
    (notice: string) => {
      cancelDrains(me.id, id)
      offlineProfile.forgetDoc(me.id, id)
      void localStore.clear(me.id, id)
      leave(notice)
    },
    [id, me.id, localStore, leave],
  )

  useEffect(() => {
    let cancelled = false
    setDoc(null)
    setLoadError(null)
    setNoAccess(false)
    api.getDocument(id).then(
      (d) => {
        offlineProfile.saveDoc(me.id, d)
        if (!cancelled) setDoc(d)
      },
      (err) => {
        if (cancelled) return
        // Offline: reopen from what this device remembers about the document.
        const cached = err instanceof ApiError && err.isNetworkError ? offlineProfile.loadDoc(me.id, id) : null
        if (cached) setDoc(cached)
        else if (err instanceof ApiError && err.status === 404) setNoAccess(true)
        else setLoadError(describeError(err, 'open'))
      },
    )
    return () => {
      cancelled = true
    }
  }, [api, id, me.id])

  const { readOnly, session, local, discardLocal, provider, state, user, peers } = useEditorSession(doc, me)

  // Ask the REST API what changed: our role, or whether we still have access at all.
  const titleRef = useRef('')
  titleRef.current = doc?.title ?? ''
  const recheckAccess = useCallback(
    async (thenReconnect: boolean) => {
      try {
        const fresh = await api.getDocument(id)
        setDoc(fresh)
        provider?.setReadOnly(fresh.role === 'viewer')
        if (thenReconnect) provider?.reconnect()
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) {
          loseAccess(`You no longer have access to “${titleRef.current}”. Ask its owner to share it again.`)
        }
        // 401 is handled globally (back to log in); network errors: the provider keeps retrying.
      }
    },
    [api, id, provider, loseAccess],
  )

  useEffect(() => {
    if (!provider) return
    let forbiddenInARow = 0
    const onSynced = () => {
      forbiddenInARow = 0
    }
    const onStopped = (reason: string) => {
      // 4403 means our role changed: refetch it and reconnect. If the server
      // keeps refusing a role the API grants, stop instead of looping.
      if (reason === 'forbidden' && ++forbiddenInARow <= 2) void recheckAccess(true)
      else if (reason === 'forbidden') setAccessError(true)
      if (reason === 'deleted') loseAccess(`“${titleRef.current}” was moved to the trash or deleted by its owner.`)
    }
    // The upgrade was refused or the server is down: find out which.
    const onConnectFailed = () => void recheckAccess(false)
    provider.on('synced', onSynced)
    provider.on('stopped', onStopped)
    provider.on('connect-failed', onConnectFailed)
    return () => {
      provider.off('synced', onSynced)
      provider.off('stopped', onStopped)
      provider.off('connect-failed', onConnectFailed)
    }
  }, [provider, recheckAccess, loseAccess])

  const { sessionEnded, registerUnsavedGuard, confirmSessionEnded } = useAuth()
  useEffect(() => {
    if (!provider) return
    return registerUnsavedGuard(() => provider.hasUnsavedChanges)
  }, [provider, registerUnsavedGuard])

  // Closing the tab with unacked edits would lose them (local storage comes with offline support).
  useEffect(() => {
    if (!provider) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      if (provider.hasUnsavedChanges) e.preventDefault()
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [provider])

  const editable = canEdit(readOnly, incompatible, state, local)

  // Keyboard users land in the text once it can be edited, unless they already moved on.
  const focusedOnce = useRef(false)
  useEffect(() => {
    if (!editor || !editable || focusedOnce.current) return
    focusedOnce.current = true
    const active = document.activeElement
    // view.focus() acts now. editor.commands.focus() is deferred to a later
    // frame, so on a slow device it could land after a dialog had taken focus
    // and pull focus out of it (#111).
    if (!active || active === document.body) editor.view.focus()
  }, [editor, editable])

  /** A newer app wrote content we cannot show: stop syncing before anything is written back. */
  const onIncompatible = useCallback(() => {
    provider?.stopIncompatible()
    setIncompatible(true)
  }, [provider])

  /** Keep the current text as a version, then apply the chosen one as a normal edit. */
  async function restore(version: VersionWithState) {
    if (!session || !doc) return
    setPageNotice(null)
    try {
      docFromState(version.state).destroy()
    } catch {
      setPageNotice({ text: 'This version cannot be restored: its saved content is damaged. Choose another version.', error: true })
      return
    }
    let kept: string
    try {
      kept = (await api.saveVersion(doc.id, beforeRestoringName(version.name), encodeDocState(session.doc))).name
    } catch (err) {
      setPageNotice({ text: `Nothing was restored: the current text could not be kept first. ${describeError(err, 'create')}`, error: true })
      return
    }
    restoreBody(session.doc, version.state, BODY_FIELD)
    setPreview(null)
    setPanel(null)
    setPageNotice({
      text: `Restored “${version.name}”. The text it replaced is saved as “${kept}”.`,
      error: false,
    })
  }

  /** A copy owned by me (any reader may copy); opens it. */
  async function makeCopy() {
    if (!doc) return
    setCopying(true)
    setPageNotice(null)
    try {
      const copy = await api.duplicateDocument(doc.id)
      navigate(`/d/${copy.id}`)
    } catch (err) {
      setPageNotice({ text: `No copy was made. ${describeError(err, 'copy')}`, error: true })
    } finally {
      setCopying(false)
    }
  }

  function download(format: 'md' | 'html') {
    if (!editor || !doc) return
    const json = editor.getJSON()
    if (format === 'md') downloadFile(exportFileName(doc.title, 'md'), docToMarkdown(json), 'text/markdown;charset=utf-8')
    else downloadFile(exportFileName(doc.title, 'html'), docToHtml(json, doc.title), 'text/html;charset=utf-8')
  }

  if (noAccess) return <NeedAccess docId={id} />

  return (
    <div className="app editor-app">
      <AppHeader>
        <EditorTitle title={doc?.title} failed={!!loadError} />
        {session && <EditorMeta state={state} readOnly={readOnly} peers={peers} onRetry={() => provider?.reconnect()} />}
        {doc && (
          <EditorActions
            doc={doc}
            panel={panel}
            onTogglePanel={(which) => setPanel((p) => (p === which ? null : which))}
            canDownload={!!editor && !preview}
            copying={copying}
            onCopy={() => void makeCopy()}
            onDownload={download}
            onShare={() => setSharing(true)}
          />
        )}
      </AppHeader>
      {sharing && doc && (
        <ShareDialog
          doc={doc}
          me={me.username}
          onClose={() => setSharing(false)}
          onLeft={() => loseAccess(`You left “${doc.title}”.`)}
          onDocChange={(fresh) => {
            // Link access changed, or ownership moved: our role may differ now.
            setDoc(fresh)
            offlineProfile.saveDoc(me.id, fresh)
            provider?.setReadOnly(fresh.role === 'viewer')
          }}
        />
      )}

      <EditorBanners
        loadError={loadError}
        incompatible={incompatible}
        readOnly={readOnly}
        stopReason={state.stopReason}
        accessError={accessError}
        pageNotice={pageNotice}
        onBack={() => navigate('/')}
        onDiscard={() => void discardLocal()}
        onRetry={() => provider?.reconnect()}
      />
      {sessionEnded && (
        <ReauthForm
          username={me.username}
          onLoggedIn={() => provider?.reconnect()}
          onDiscard={confirmSessionEnded}
        />
      )}

      <EditorDesk
        panel={panel}
        session={session && doc ? { session, doc } : null}
        loading={!loadError}
        preview={preview}
        editor={editor}
        user={user}
        me={{ id: me.id, name: me.username }}
        editable={editable}
        readOnly={readOnly}
        incompatible={incompatible}
        onEditor={setEditor}
        onIncompatible={onIncompatible}
        onPreview={setPreview}
        onRestore={(v) => void restore(v)}
      />
    </div>
  )
}

/** The live session of an open document: sync state, this user's ink and who else is here. */
function useEditorSession(doc: DocumentInfo | null, me: { id: number; username: string }) {
  const { createSocket, localStore } = useServices()
  const readOnly = doc?.role === 'viewer'
  const { session, local, discardLocal } = useCollabSession(doc ? doc.id : null, me.id, createSocket, localStore, readOnly)
  const provider = session?.provider ?? null
  const state = useProviderState(provider)
  const user = useMemo<AwarenessUser>(() => ({ id: me.id, name: me.username, color: inkFor(me.id) }), [me.id, me.username])
  const peers = usePeers(provider?.awareness ?? null, user)
  return { readOnly, session, local, discardLocal, provider, state, user, peers }
}

/**
 * Editable once synced, or offline when this device holds a copy (an empty
 * copy waits for the server, so a first paragraph is not typed twice).
 */
function canEdit(
  readOnly: boolean,
  incompatible: boolean,
  state: { everSynced: boolean; stopReason: string | null },
  local: { ready: boolean; hasContent: boolean },
): boolean {
  if (readOnly || incompatible || state.stopReason !== null) return false
  return state.everSynced || (local.ready && local.hasContent)
}

function EditorTitle({ title, failed }: { title: string | undefined; failed: boolean }) {
  return (
    <h1 className="editor-title" title={title}>
      {title ?? (failed ? 'Document' : 'Opening…')}
    </h1>
  )
}

function EditorMeta(props: {
  state: ReturnType<typeof useProviderState>
  readOnly: boolean
  peers: ReturnType<typeof usePeers>
  onRetry: () => void
}) {
  return (
    <div className="editor-meta">
      <SyncStatusLine state={props.state} readOnly={props.readOnly} onRetry={props.onRetry} />
      <People peers={props.peers} />
    </div>
  )
}

/** The document (or its loading line) and the side panel. */
function EditorDesk(props: {
  panel: Panel | null
  session: { session: Session; doc: DocumentInfo } | null
  loading: boolean
  preview: VersionWithState | null
  editor: Editor | null
  user: AwarenessUser
  me: { id: number; name: string }
  editable: boolean
  readOnly: boolean
  incompatible: boolean
  onEditor: (editor: Editor | null) => void
  onIncompatible: () => void
  onPreview: (version: VersionWithState | null) => void
  onRestore: (version: VersionWithState) => void
}) {
  const { panel, session: open, preview, editable } = props
  return (
    <main className="desk">
      <div className={`desk__layout${panel ? ' desk__layout--panel' : ''}`}>
        {open ? (
          <EditorBody
            session={open.session}
            doc={open.doc}
            preview={preview}
            user={props.user}
            editable={editable}
            canFormat={!props.readOnly && !props.incompatible}
            onEditor={props.onEditor}
            onIncompatible={props.onIncompatible}
            onBack={() => props.onPreview(null)}
            onRestore={props.onRestore}
          />
        ) : (
          props.loading && <p className="desk__loading">Opening document…</p>
        )}
        {panel && open && (
          <SidePanel
            panel={panel}
            doc={open.doc}
            session={open.session}
            editor={preview ? null : props.editor}
            me={props.me}
            editable={editable}
            canComment={!props.readOnly && editable}
            onPreview={props.onPreview}
          />
        )}
      </div>
    </main>
  )
}

type Panel = 'versions' | 'comments'

/** The header buttons that act on an open document. */
function EditorActions(props: {
  doc: DocumentInfo
  panel: Panel | null
  onTogglePanel: (which: Panel) => void
  canDownload: boolean
  copying: boolean
  onCopy: () => void
  onDownload: (format: 'md' | 'html') => void
  onShare: () => void
}) {
  const { doc, panel, onTogglePanel } = props
  return (
    <>
      <button
        type="button"
        className="button editor-share"
        aria-expanded={panel === 'comments'}
        aria-controls="side-panel"
        onClick={() => onTogglePanel('comments')}
      >
        Comments
      </button>
      <button
        type="button"
        className="button editor-share"
        aria-expanded={panel === 'versions'}
        aria-controls="side-panel"
        onClick={() => onTogglePanel('versions')}
      >
        Versions
      </button>
      <FileMenu
        canDownload={props.canDownload}
        copying={props.copying}
        onCopy={props.onCopy}
        onDownload={props.onDownload}
        onPrint={() => window.print()}
      />
      <button type="button" className="button editor-share" onClick={props.onShare}>
        {doc.role === 'owner' ? 'Share' : 'People'}
      </button>
    </>
  )
}

function ReloadBanner({ text, button }: { text: string; button: string }) {
  return (
    <div className="editor-banner notice notice--error" role="alert">
      <p>{text}</p>
      <button type="button" className="button" onClick={() => window.location.reload()}>
        {button}
      </button>
    </div>
  )
}

/** Notices above the document: load errors, stopped sync, read-only, results. */
function EditorBanners(props: {
  loadError: string | null
  incompatible: boolean
  readOnly: boolean
  stopReason: string | null
  accessError: boolean
  pageNotice: { text: string; error: boolean } | null
  onBack: () => void
  onDiscard: () => void
  onRetry: () => void
}) {
  const { loadError, stopReason, pageNotice } = props
  return (
    <>
      {loadError && (
        <div className="editor-banner notice notice--error" role="alert">
          <p>{loadError}</p>
          <button type="button" className="button" onClick={props.onBack}>
            Back to documents
          </button>
        </div>
      )}
      {props.incompatible && (
        <ReloadBanner text="This document was changed by a newer version of the app. Reload to continue." button="Reload" />
      )}
      {props.readOnly && <p className="editor-banner notice">You can read this document. Ask its owner if you need to edit it.</p>}
      {stopReason === 'too-large' && (
        <div className="editor-banner notice notice--error" role="alert">
          <p>
            Your unsaved changes are too large to save (the limit is 1 MiB per change), and undoing them does not make
            them smaller. Copy any text you want to keep, then discard the unsaved changes to continue from the saved
            document.
          </p>
          <button type="button" className="button" onClick={props.onDiscard}>
            Discard unsaved changes
          </button>
        </div>
      )}
      {stopReason === 'storage-full' && (
        <div className="editor-banner notice notice--error" role="alert">
          <p>
            Your last changes are not saved: the storage of this document’s owner is full. They are kept on this device.
            The owner can make room by deleting documents for good from the trash; then try again.
          </p>
          <button type="button" className="button" onClick={props.onRetry}>
            Try again
          </button>
        </div>
      )}
      {props.accessError && stopReason === 'forbidden' && (
        <ReloadBanner
          text="The server refused this connection although you have access. Reload the page to try again."
          button="Reload page"
        />
      )}
      {stopReason === 'protocol-error' && (
        <ReloadBanner text="The server could not read a message from this page. Reload the page to keep editing." button="Reload page" />
      )}
      {pageNotice && (
        <p className={`editor-banner notice${pageNotice.error ? ' notice--error' : ''}`} role={pageNotice.error ? 'alert' : 'status'}>
          {pageNotice.text}
        </p>
      )}
    </>
  )
}

type Session = NonNullable<ReturnType<typeof useCollabSession>['session']>

/** The editor, or a version being previewed in its place. */
function EditorBody(props: {
  session: Session
  doc: DocumentInfo
  preview: VersionWithState | null
  user: AwarenessUser
  editable: boolean
  canFormat: boolean
  onEditor: (editor: Editor | null) => void
  onIncompatible: () => void
  onBack: () => void
  onRestore: (version: VersionWithState) => void
}) {
  const { preview } = props
  if (preview) {
    return <VersionPreview version={preview} canRestore={props.editable} onBack={props.onBack} onRestore={() => props.onRestore(preview)} />
  }
  return (
    <CollabEditor
      session={props.session}
      user={props.user}
      editable={props.editable}
      title={props.doc.title}
      onEditor={props.onEditor}
      onIncompatible={props.onIncompatible}
      canFormat={props.canFormat}
    />
  )
}

/** Versions or comments, beside the document. */
function SidePanel(props: {
  panel: Panel
  doc: DocumentInfo
  session: Session
  editor: Editor | null
  me: { id: number; name: string }
  editable: boolean
  canComment: boolean
  onPreview: (version: VersionWithState) => void
}) {
  const { panel, session } = props
  const title = panel === 'versions' ? 'Versions' : 'Comments'
  return (
    <aside id="side-panel" className="side-panel" aria-label={title}>
      <h2>{title}</h2>
      {panel === 'versions' ? (
        <VersionsPanel
          docId={props.doc.id}
          doc={session.doc}
          canSave={props.editable}
          role={props.doc.role}
          me={props.me.name}
          onPreview={props.onPreview}
        />
      ) : (
        <CommentsPanel doc={session.doc} editor={props.editor} me={props.me} canComment={props.canComment} />
      )}
    </aside>
  )
}

/**
 * Shown when the session ends while this tab holds edits the server never got:
 * log in again here, without leaving the page, and the edits are sent.
 */
function ReauthForm({ username, onLoggedIn, onDiscard }: { username: string; onLoggedIn: () => void; onDiscard: () => void }) {
  const { login } = useAuth()
  const id = useId()
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)

  async function onSubmit(e: FormEvent) {
    e.preventDefault()
    if (!password) return setError('Enter your password.')
    setPending(true)
    setError(null)
    try {
      await login({ username, password })
      onLoggedIn()
    } catch (err) {
      setError(describeError(err, 'login'))
      setPending(false)
    }
  }

  return (
    <form className="editor-banner notice notice--error reauth" onSubmit={onSubmit} aria-label="Log in again to save your changes" noValidate>
      <p>
        Your session has ended. Your latest edits are kept in this tab: log in again as <strong>{username}</strong> to
        save them.
      </p>
      <div className="reauth__row">
        <label htmlFor={`${id}-password`}>Password</label>
        <input
          id={`${id}-password`}
          className="input"
          type="password"
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
        <button type="submit" className="button button--primary" disabled={pending}>
          {pending ? 'Logging in…' : 'Log in'}
        </button>
        <button type="button" className="button" onClick={onDiscard} disabled={pending}>
          Leave without saving
        </button>
      </div>
      {error && (
        <p className="field__error" role="alert">
          {error}
        </p>
      )}
    </form>
  )
}

/**
 * Opening a document you have no role in. The page says nothing about the
 * document itself (a 404 never reveals whether it exists); the request is
 * accepted either way and reaches the owner only if there is one.
 */
function NeedAccess({ docId }: { docId: string }) {
  const { api } = useServices()
  const [state, setState] = useState<'idle' | 'sending' | 'sent'>('idle')
  const [error, setError] = useState<string | null>(null)

  async function request() {
    setState('sending')
    setError(null)
    try {
      await api.requestAccess(docId)
      setState('sent')
    } catch (err) {
      setError(describeError(err, 'share'))
      setState('idle')
    }
  }

  return (
    <div className="app">
      <AppHeader />
      <main className="dashboard">
        <div className="dashboard__sheet need-access">
          <h1>You need access</h1>
          <p>
            Ask the owner to share this document with you, or request access here. If another of your accounts has
            access, log in with that one.
          </p>
          {state === 'sent' ? (
            <p className="notice" role="status">
              Request sent. The owner will see it.
            </p>
          ) : (
            <button type="button" className="button button--primary" onClick={() => void request()} disabled={state === 'sending'}>
              {state === 'sending' ? 'Sending…' : 'Request access'}
            </button>
          )}
          {error && (
            <p className="notice notice--error" role="alert">
              {error}
            </p>
          )}
          <p className="need-access__back">
            <Link to="/">Back to documents</Link>
          </p>
        </div>
      </main>
    </div>
  )
}
