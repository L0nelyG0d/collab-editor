import type { LocalDocHandle, LocalDocStore } from './localStore'

/**
 * Defers loading the real store (y-indexeddb, with Yjs) until a document is
 * opened or cleared, so the log in page and the dashboard stay small.
 */
export function lazyLocalStore(load: () => Promise<LocalDocStore>): LocalDocStore {
  let store: Promise<LocalDocStore> | null = null
  const get = () => (store ??= load())
  return {
    open(userId, docId, doc): LocalDocHandle {
      let inner: LocalDocHandle | null = null
      let destroyed = false
      const whenLoaded = get().then((s) => {
        if (destroyed) return
        inner = s.open(userId, docId, doc)
        return inner.whenLoaded
      })
      return {
        whenLoaded,
        destroy() {
          destroyed = true
          inner?.destroy()
        },
      }
    },
    clear: async (userId, docId) => (await get()).clear(userId, docId),
    clearAll: async () => (await get()).clearAll(),
  }
}
