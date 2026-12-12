import type { DocumentInfo, User } from '../services/types'

/**
 * What the app needs to reopen a document without a connection: who is
 * signed in, the document's title and role, and which documents hold edits
 * the server lacks. Everything is under the
 * "collab:" prefix and is removed on log out.
 */
const PREFIX = 'collab:'
const ME = `${PREFIX}me`
const docKey = (userId: number, docId: string) => `${PREFIX}doc:${userId}:${docId}`
const UNSYNCED = `${PREFIX}unsynced:`
/** Set after an offline log out: the server session still has to be ended. */
const LOGOUT_PENDING = `${PREFIX}logout-pending`
const unsyncedKey = (userId: number, docId: string) => `${UNSYNCED}${userId}:${docId}`

function read<T>(key: string, valid: (v: unknown) => v is T): T | null {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(key) ?? 'null')
    return valid(v) ? v : null
  } catch {
    return null
  }
}

const isUser = (v: unknown): v is User =>
  !!v && typeof v === 'object' && typeof (v as User).id === 'number' && typeof (v as User).username === 'string'

const isDoc = (v: unknown): v is DocumentInfo =>
  !!v &&
  typeof v === 'object' &&
  typeof (v as DocumentInfo).id === 'string' &&
  typeof (v as DocumentInfo).title === 'string' &&
  ['owner', 'editor', 'viewer'].includes((v as DocumentInfo).role)

/**
 * A copy saved by an older version of the app may lack fields that the API
 * now always sends (#64), so fill them with their empty values.
 */
function withWireDefaults(d: DocumentInfo | null): DocumentInfo | null {
  return d && { ...d, linkRole: d.linkRole ?? null, viaLink: d.viaLink ?? false, trashedAt: d.trashedAt ?? null }
}

export const offlineProfile = {
  saveMe: (u: User) => localStorage.setItem(ME, JSON.stringify(u)),
  loadMe: () => read(ME, isUser),
  /** After the session ended: nobody is signed in offline any more; the copies stay for the same user's next log in. */
  forgetMe: () => localStorage.removeItem(ME),
  /** Whether this device holds signed-in data or copies of a user other than userId. */
  holdsOtherUser(userId: number): boolean {
    const me = read(ME, isUser)
    if (me && me.id !== userId) return true
    return Object.keys(localStorage).some((k) => {
      const m = /^collab:(?:doc|unsynced):(\d+):/.exec(k)
      return m !== null && Number(m[1]) !== userId
    })
  },
  markLogoutPending: () => localStorage.setItem(LOGOUT_PENDING, '1'),
  logoutPending: () => localStorage.getItem(LOGOUT_PENDING) !== null,
  clearLogoutPending: () => localStorage.removeItem(LOGOUT_PENDING),
  saveDoc: (userId: number, d: DocumentInfo) => localStorage.setItem(docKey(userId, d.id), JSON.stringify(d)),
  loadDoc: (userId: number, docId: string) => withWireDefaults(read(docKey(userId, docId), isDoc)),
  forgetDoc(userId: number, docId: string) {
    localStorage.removeItem(docKey(userId, docId))
    localStorage.removeItem(unsyncedKey(userId, docId))
  },
  /** Remembers, across pages and reloads, that the local copy holds edits the server has not acked. */
  setUnsynced(userId: number, docId: string, unsynced: boolean) {
    if (unsynced) localStorage.setItem(unsyncedKey(userId, docId), '1')
    else localStorage.removeItem(unsyncedKey(userId, docId))
  },
  /** Whether a localStorage key is the unsynced note of this user's document. */
  isUnsyncedKey: (key: string, userId: number, docId: string) => key === unsyncedKey(userId, docId),
  /** Whether this user's document is noted as holding edits the server has not acked. */
  isUnsynced: (userId: number, docId: string) => localStorage.getItem(unsyncedKey(userId, docId)) !== null,
  /** Whether anyone has unsynced edits on this device (log out clears every local copy), and the titles of this user's. */
  unsynced(userId: number): { any: boolean; titles: string[] } {
    const keys = Object.keys(localStorage).filter((k) => k.startsWith(UNSYNCED))
    const own = `${UNSYNCED}${userId}:`
    const titles = keys
      .filter((k) => k.startsWith(own))
      .map((k) => read(docKey(userId, k.slice(own.length)), isDoc)?.title)
      .filter((t) => t !== undefined)
    return { any: keys.length > 0, titles }
  },
  clear() {
    for (const k of Object.keys(localStorage)) if (k.startsWith(PREFIX)) localStorage.removeItem(k)
  },
}
