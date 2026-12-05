import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from 'react'
import type { Awareness } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { isAwarenessUser } from './inks'
import { CollabProvider, documentSocketUrl, type StopReason, type SyncStatus, type WebSocketFactory } from './provider'

export interface CollabSession {
  doc: Y.Doc
  provider: CollabProvider
}

/**
 * Creates the Y.Doc and provider for one document and tears them down when
 * the document changes or the page unmounts. Returns null until created.
 */
export function useCollabSession(docId: string | null, createSocket: WebSocketFactory, readOnly: boolean) {
  const [session, setSession] = useState<CollabSession | null>(null)

  useEffect(() => {
    if (!docId) return
    const doc = new Y.Doc()
    const provider = new CollabProvider({ url: documentSocketUrl(docId), doc, readOnly, createSocket })
    setSession({ doc, provider })
    return () => {
      provider.destroy()
      doc.destroy()
      setSession(null)
    }
    // readOnly is deliberately not a dependency: a role change is applied
    // below without rebuilding the document.
  }, [docId, createSocket])

  useEffect(() => {
    session?.provider.setReadOnly(readOnly)
  }, [session, readOnly])

  return session
}

export interface ProviderSnapshot {
  status: SyncStatus
  unsaved: boolean
  stopReason: StopReason | null
  everSynced: boolean
}

/** Subscribes to the provider's status. */
export function useProviderState(provider: CollabProvider | null): ProviderSnapshot {
  const [everSynced, setEverSynced] = useState(false)
  const [snapshot, setSnapshot] = useState<Omit<ProviderSnapshot, 'everSynced'>>({
    status: 'syncing',
    unsaved: false,
    stopReason: null,
  })

  useEffect(() => {
    if (!provider) return
    const read = () =>
      setSnapshot({ status: provider.status, unsaved: provider.hasUnsavedChanges, stopReason: provider.stopReason })
    const onSynced = () => setEverSynced(true)
    read()
    setEverSynced(provider.isSynced)
    provider.on('status', read)
    provider.on('stopped', read)
    provider.on('synced', onSynced)
    return () => {
      provider.off('status', read)
      provider.off('stopped', read)
      provider.off('synced', onSynced)
      setEverSynced(false)
    }
  }, [provider])

  return { ...snapshot, everSynced }
}

/** Someone in the document. No colour: the ink is always derived from `id`. */
export interface Peer {
  id: number
  name: string
  isSelf: boolean
}

/**
 * People in the document right now, one entry per user (a person with two
 * tabs open appears once), the local user first.
 */
export function usePeers(awareness: Awareness | null): Peer[] {
  const subscribe = useCallback(
    (onChange: () => void) => {
      awareness?.on('change', onChange)
      return () => awareness?.off('change', onChange)
    },
    [awareness],
  )
  // Snapshot as a string so unchanged states compare equal and React can bail out.
  const key = useSyncExternalStore(subscribe, () => (awareness ? peersKey(awareness) : ''))
  return useMemo(() => parsePeers(key), [key])
}

function peersKey(awareness: Awareness): string {
  const self = awareness.clientID
  const byUser = new Map<number, Peer>()
  awareness.getStates().forEach((state, clientId) => {
    const user: unknown = state?.user
    if (!isAwarenessUser(user)) return
    const existing = byUser.get(user.id)
    byUser.set(user.id, { id: user.id, name: user.name, isSelf: existing?.isSelf || clientId === self })
  })
  const peers = [...byUser.values()].sort((a, b) => Number(b.isSelf) - Number(a.isSelf) || a.name.localeCompare(b.name))
  return JSON.stringify(peers)
}

function parsePeers(key: string): Peer[] {
  return key ? (JSON.parse(key) as Peer[]) : []
}
