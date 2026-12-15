import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import type { Awareness } from 'y-protocols/awareness'
import * as Y from 'yjs'
import { fromBase64, toBase64 } from '../lib/base64'
import { offlineProfile } from '../lib/offlineProfile'
import { cancelDrains, registerDrain } from './drainingSessions'
import { isAwarenessUser } from './inks'
import type { LocalDocStore } from './localStore'
import { CollabProvider, documentSocketUrl, type StopReason, type SyncStatus, type WebSocketFactory } from './provider'

export interface CollabSession {
  doc: Y.Doc
  provider: CollabProvider
}

/** State vectors alone do not cover deletions; compare both halves of a Yjs snapshot. */
function coversRevision(saved: Y.Snapshot, proof: string): boolean {
  try {
    const edited = Y.decodeSnapshot(fromBase64(proof))
    for (const [client, clock] of edited.sv) {
      if ((saved.sv.get(client) ?? 0) < clock) return false
    }
    return Y.equalDeleteSets(saved.ds, Y.mergeDeleteSets([saved.ds, edited.ds]))
  } catch {
    // An unreadable mark cannot prove the corresponding edit was saved.
    return false
  }
}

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
  /** The open session's discard, with the document and user it belongs to; null once the hook unmounts. */
  const teardownRef = useRef<{ docId: string; userId: number; discard: () => void } | null>(null)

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
    const notedAtStart = offlineProfile.isUnsynced(userId, docId)
    const legacyAtStart = offlineProfile.legacyUnsynced(userId, docId)
    let loaded = false
    let offered = false
    let revision: string | null = null
    let cancelLeave: (() => void) | null = null
    const mayClear = () => provider.isSynced && offered && (loaded || (!notedAtStart && revision !== null))
    const acknowledge = (legacy: string | null, saved = Y.snapshot(doc)) => {
      offlineProfile.acknowledgeUnsynced(userId, docId, (proof, key) =>
        (loaded || key === revision) && coversRevision(saved, proof), legacy,
      )
      revision = null
    }
    const noteUnsynced = (edited = false) => {
      if (provider.isReadOnly) offered = false
      if (provider.hasUnsavedChanges) {
        if (edited || revision === null) {
          revision = offlineProfile.recordUnsynced(userId, docId, toBase64(Y.encodeSnapshot(Y.snapshot(doc))), revision)
        }
      } else if (mayClear()) {
        acknowledge(loaded ? legacyAtStart : null)
      }
    }
    const onStatus = () => noteUnsynced()
    const onLocalEdit = (_update: Uint8Array, origin: unknown) => {
      if (origin !== provider) noteUnsynced(true)
    }
    const onStorage = (e: StorageEvent) => {
      if (e.key === null || (offlineProfile.isProfileKey(e.key) && e.newValue === null)) {
        cancelLeave?.()
      } else if (alive && offlineProfile.isUnsyncedKey(e.key, userId, docId) && e.newValue === null &&
        provider.hasUnsavedChanges) {
        offlineProfile.reassertUnsynced(userId, docId)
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
      const leavingState = !provider.isReadOnly && mayClear() ? Y.snapshot(doc) : null
      provider.off('status', onStatus)
      provider.off('synced', onSynced)
      doc.off('update', onLocalEdit)
      // Once the editor leaves, neither remote frames nor a late local load
      // should be able to refill a copy that logout or discard is deleting.
      copy.destroy()
      setSession(null)
      setLocal({ ready: false, hasContent: false })

      let unregister = () => {}
      let finished = false
      const finish = (saved: boolean) => {
        if (finished) return
        finished = true
        unregister()
        window.removeEventListener('storage', onStorage)
        if (saved && leavingState) acknowledge(null, leavingState)
        doc.destroy()
      }
      const cancel = () => {
        provider.destroy()
        finish(false)
      }
      if (discard) {
        cancel()
      } else {
        cancelLeave = cancel
        unregister = registerDrain(userId, docId, cancel)
        void provider.leave().then(finish)
      }
    }
    const open = { docId, userId, discard: () => teardown(true) }
    teardownRef.current = open
    return () => {
      if (teardownRef.current === open) teardownRef.current = null
      teardown(false)
    }
    // readOnly is deliberately not a dependency: a role change is applied
    // below without rebuilding the document.
  }, [docId, userId, createSocket, localStore, generation])

  /**
   * Drops every change the server does not have (this tab's and the device's
   * stored copy) and opens the document again from the server.
   */
  const discardLocal = useCallback(async () => {
    // A callback kept from an earlier document or a closed editor must not
    // tear down, or clear the copy of, the session open now (#261).
    const open = teardownRef.current
    if (!docId || open?.docId !== docId || open.userId !== userId) return
    cancelDrains(userId, docId)
    open.discard()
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
