import { IndexeddbPersistence } from 'y-indexeddb'
import type { LocalDocStore } from './localStore'

const PREFIX = 'collab-doc:'
/** Names of the databases this app created, for browsers without indexedDB.databases(). */
const REGISTRY = 'collab:local-docs'

const dbName = (userId: number, docId: string) => `${PREFIX}${userId}:${docId}`

function registry(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(REGISTRY) ?? '[]')
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string' && x.startsWith(PREFIX)) : []
  } catch {
    return []
  }
}

function writeRegistry(names: string[]) {
  localStorage.setItem(REGISTRY, JSON.stringify([...new Set(names)]))
}

/** Deletes a database; an open connection only delays it, so do not wait for "blocked". */
function deleteDb(name: string): Promise<void> {
  return new Promise((resolve) => {
    const req = indexedDB.deleteDatabase(name)
    req.onsuccess = req.onerror = req.onblocked = () => resolve()
  })
}

/** y-indexeddb, one database per user and document. */
export function createIndexedDbStore(): LocalDocStore {
  return {
    open(userId, docId, doc) {
      const name = dbName(userId, docId)
      writeRegistry([...registry(), name])
      const persistence = new IndexeddbPersistence(name, doc)
      return {
        whenLoaded: persistence.whenSynced.then(() => undefined),
        destroy: () => void persistence.destroy(),
      }
    },
    async clear(userId, docId) {
      const name = dbName(userId, docId)
      writeRegistry(registry().filter((n) => n !== name))
      await deleteDb(name)
    },
    async clearAll() {
      const names = new Set(registry())
      if (typeof indexedDB.databases === 'function') {
        for (const db of await indexedDB.databases()) if (db.name?.startsWith(PREFIX)) names.add(db.name)
      }
      localStorage.removeItem(REGISTRY)
      await Promise.all([...names].map(deleteDb))
    },
  }
}
