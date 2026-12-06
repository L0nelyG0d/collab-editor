import { useEffect, useRef, useState } from 'react'
import type { ProviderSnapshot } from '../collab/useCollab'

export function statusText(s: Pick<ProviderSnapshot, 'status' | 'unsaved'> & { readOnly?: boolean }): string {
  // Edits made before losing the right to edit can never be sent from here.
  if (s.readOnly && s.unsaved) return 'Not saved: read-only'
  switch (s.status) {
    case 'saved':
      return 'Saved'
    case 'syncing':
      return 'Syncing…'
    case 'offline':
      return s.unsaved ? 'Offline, changes not saved yet' : 'Offline'
  }
}

/**
 * Shows offline, syncing or saved. Screen readers hear only the changes that
 * matter (going offline, coming back), not every save while typing.
 */
export function SyncStatusLine({
  state,
  readOnly = false,
  onRetry,
}: {
  state: ProviderSnapshot
  readOnly?: boolean
  onRetry: () => void
}) {
  const text = statusText({ ...state, readOnly })
  const [announcement, setAnnouncement] = useState('')
  const wasOffline = useRef(false)

  useEffect(() => {
    const offline = state.status === 'offline'
    if (offline && !wasOffline.current) {
      setAnnouncement(
        state.unsaved ? 'Connection lost. Keep this tab open; your changes will sync when it is back.' : 'Connection lost. Reconnecting.',
      )
    } else if (!offline && wasOffline.current) {
      setAnnouncement('Back online.')
    }
    wasOffline.current = offline
  }, [state.status, state.unsaved])

  return (
    <div className={`sync-status sync-status--${state.status}`}>
      <span className="sync-status__dot" aria-hidden="true" />
      <span className="sync-status__text" data-testid="sync-status">
        {text}
      </span>
      {state.status === 'offline' && !state.stopReason && (
        <button type="button" className="button button--quiet sync-status__retry" onClick={onRetry}>
          Retry now
        </button>
      )}
      <span className="visually-hidden" role="status">
        {announcement}
      </span>
    </div>
  )
}
