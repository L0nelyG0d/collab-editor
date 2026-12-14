import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import type { Awareness } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { offlineProfile } from '../lib/offlineProfile'
import { isAwarenessUser } from './inks'
import type { LocalDocStore } from './localStore'
import { CollabProvider, documentSocketUrl, type StopReason, type SyncStatus, type WebSocketFactory } from './provider'

export interface CollabSession {
  doc: Y.Doc
  provider: CollabProvider
}

// A leave can finish after another editor for the same document has opened in
// this tab. The departing session must then leave the shared mark to that editor.
const noteOwners = new Map<string, symbol>()

interface LocalCopy {
  /** The device's stored copy has been applied (or there was none). */
  ready: boolean
  /** It held content: the document can be edited before the first sync. */
  hasContent: boolean
}

/**
 * Creates the Y.Doc, its local copy (IndexedDB) and the provider for one
 * document, and tears them down when the document changes or the page
 * unmounts. The local copy and the server sync start together; whichever
 * finishes first fills the document, and Yjs merges the other.
 */
export function useCollabSession(
  docId: string | null,
  userId: number,
  createSocket: WebSocketFactory,
  localStore: LocalDocStore,
  readOnly: boolean,
) {
  const [session, setSession] = useState<CollabSession | null>(null)
  const [local, setLocal] = useState<LocalCopy>({ ready: false, hasContent: false })
  /** Bumped to rebuild the session from the server after discarding the local copy. */
  const [generation, setGeneration] = useState(0)
  const teardownRef = useRef<(() => void) | null>(null)

  useEffect(() => {
    if (!docId) return
    let alive = true
    const doc = new Y.Doc()
    const copy = localStore.open(userId, docId, doc)
    const provider = new CollabProvider({ url: documentSocketUrl(docId), doc, readOnly, createSocket })
    // Log out deletes local copies, also of documents that are closed by then:
    // note which ones hold edits the server lacks. The note is set as soon as
    // an edit is unacked, and cleared only when the server has every edit:
    // - the last SYNC_DONE ran while editable (it sends all the server lacks)
    //   and the session has not been read-only since: a viewer's provider
    //   ignores local edits, so it never gets them acknowledged (#95);
    // - nothing is pending;
    // - the stored copy is in the Y.Doc (#87). If it has not loaded (it may
    //   never load when IndexedDB fails), only a note this session set is
    //   cleared, and only when there was none at the start: the device then
    //   held no edits the server lacks (#96).
    const noteKey = `${userId}:${docId}`
    const noteOwner = Symbol()
    noteOwners.set(noteKey, noteOwner)
    const ownsNote = () => noteOwners.get(noteKey) === noteOwner
    const notedAtStart = offlineProfile.isUnsynced(userId, docId)
    let loaded = false
    let offered = false
    let noted: boolean | null = null
    let mayClearOnLeave = false
    const mayClear = () => provider.isSynced && offered && (loaded || (!notedAtStart && noted === true))
    // The note is one key per user and document, shared by every tab, so
    // another tab that has synced may clear it while this one still holds
    // unacked edits (#88). Each edit here, and each change of the key by
    // another tab, therefore writes the note again if it is gone while this
    // tab has unacked edits.
    const noteUnsynced = (reassert = false) => {
      if (provider.isReadOnly) offered = false
      const unsynced = provider.hasUnsavedChanges
      if (reassert && unsynced && noted === true && !offlineProfile.isUnsynced(userId, docId)) {
        offlineProfile.setUnsynced(userId, docId, true)
        return
      }
      if (unsynced === noted || (!unsynced && !mayClear())) return
      noted = unsynced
      offlineProfile.setUnsynced(userId, docId, unsynced)
    }
    const onStatus = () => noteUnsynced()
    const onLocalEdit = () => {
      if (alive) noteUnsynced(true)
    }
    const onStorage = (e: StorageEvent) => {
      // A whole clear (e.key null) is a log out elsewhere: leave it alone.
      if (e.key === null) {
        mayClearOnLeave = false
      } else if (offlineProfile.isUnsyncedKey(e.key, userId, docId)) {
        if (alive) noteUnsynced(true)
        else if (e.newValue !== null) mayClearOnLeave = false
        else if (ownsNote() && noted === true && provider.hasUnsavedChanges && !offlineProfile.isUnsynced(userId, docId)) {
          offlineProfile.setUnsynced(userId, docId, true)
        }
      }
    }
    const onSynced = () => {
      offered = !provider.isReadOnly
      noteUnsynced()
    }
    provider.on('status', onStatus)
    provider.on('synced', onSynced)
    doc.on('update', onLocalEdit)
    window.addEventListener('storage', onStorage)
    setSession({ doc, provider })
    const settle = () => {
      // An empty document has a one-byte state vector.
      if (alive) setLocal({ ready: true, hasContent: Y.encodeStateVector(doc).length > 1 })
    }
    copy.whenLoaded.then(
      () => {
        if (!alive) return
        loaded = true
        noteUnsynced()
        settle()
      },
      settle,
    )
    const teardown = (discard: boolean) => {
      if (!alive) return
      alive = false
      mayClearOnLeave = !provider.isReadOnly && mayClear()
      provider.off('status', onStatus)
      provider.off('synced', onSynced)
      doc.off('update', onLocalEdit)
      setSession(null)
      setLocal({ ready: false, hasContent: false })

      const finish = (saved: boolean) => {
        window.removeEventListener('storage', onStorage)
        if (ownsNote()) {
          noteOwners.delete(noteKey)
          if (saved && mayClearOnLeave) offlineProfile.setUnsynced(userId, docId, false)
        }
        copy.destroy()
        doc.destroy()
      }
      if (discard) {
        provider.destroy()
        finish(false)
      } else {
        void provider.leave().then(finish)
      }
    }
    teardownRef.current = () => teardown(true)
    return () => teardown(false)
    // readOnly is deliberately not a dependency: a role change is applied
    // below without rebuilding the document.
  }, [docId, userId, createSocket, localStore, generation])

  /**
   * Drops every change the server does not have (this tab's and the device's
   * stored copy) and opens the document again from the server.
   */
  const discardLocal = useCallback(async () => {
    if (!docId) return
    teardownRef.current?.()
    await localStore.clear(userId, docId).catch(() => undefined)
    offlineProfile.setUnsynced(userId, docId, false)
    setGeneration((g) => g + 1)
  }, [docId, userId, localStore])

  useEffect(() => {
    session?.provider.setReadOnly(readOnly)
  }, [session, readOnly])

  return { session, local, discardLocal }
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
