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
 * People in the document right now, the local user first, then one entry per
 * remote user (a person with two tabs open appears once). The local entry
 * comes from `self` (the signed-in user), never from awareness: a remote
 * client cannot rename, recolour or hide it by claiming our client id or user id.
 */
export function usePeers(awareness: Awareness | null, self: { id: number; name: string }): Peer[] {
  const subscribe = useCallback(
    (onChange: () => void) => {
      awareness?.on('change', onChange)
      return () => awareness?.off('change', onChange)
    },
    [awareness],
  )
  // Snapshot as a string so unchanged states compare equal and React can bail out.
  const key = useSyncExternalStore(subscribe, () => (awareness ? peersKey(awareness, self.id, self.name) : ''))
  return useMemo(() => parsePeers(key), [key])
}

function peersKey(awareness: Awareness, selfId: number, selfName: string): string {
  const remote = new Map<number, Peer>()
  awareness.getStates().forEach((state, clientId) => {
    if (clientId === awareness.clientID) return
    const user: unknown = state?.user
    if (!isAwarenessUser(user) || user.id === selfId || remote.has(user.id)) return
    remote.set(user.id, { id: user.id, name: user.name, isSelf: false })
  })
  const others = [...remote.values()].sort((a, b) => a.name.localeCompare(b.name) || a.id - b.id)
  return JSON.stringify([{ id: selfId, name: selfName, isSelf: true }, ...others])
}

function parsePeers(key: string): Peer[] {
  return key ? (JSON.parse(key) as Peer[]) : []
}
