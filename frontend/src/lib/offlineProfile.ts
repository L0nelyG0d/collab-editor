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
const REVISIONS = `${PREFIX}unsynced-revision:`
const TRACKED = 'tracked'
const revisionPrefix = (userId: number, docId: string) => `${REVISIONS}${userId}:${encodeURIComponent(docId)}:`
const revisionKeys = (userId: number, docId: string) => Object.keys(localStorage).filter((key) =>
  key.startsWith(revisionPrefix(userId, docId)),
)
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
      const m = /^collab:(?:doc|unsynced|unsynced-revision):(\d+):/.exec(k)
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
    offlineProfile.setUnsynced(userId, docId, false)
  },
  setUnsynced(userId: number, docId: string, unsynced: boolean) {
    if (unsynced) localStorage.setItem(unsyncedKey(userId, docId), '1')
    else {
      for (const key of revisionKeys(userId, docId)) localStorage.removeItem(key)
      localStorage.removeItem(unsyncedKey(userId, docId))
    }
  },
  /** Each edit replaces only this writer's prior revision. Another tab can
   * remove a covered revision by its immutable key without removing a newer one. */
  recordUnsynced(userId: number, docId: string, proof: string, previous: string | null): string | null {
    const nonce = Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-')
    const key = revisionPrefix(userId, docId) + nonce
    try {
      localStorage.setItem(key, proof)
    } catch {
      // A full store can still hold the small legacy mark. Without proof,
      // a departing tab must leave it for a later complete local sync.
      localStorage.setItem(unsyncedKey(userId, docId), `unknown:${nonce}`)
      return previous
    }
    offlineProfile.reassertUnsynced(userId, docId)
    if (previous) localStorage.removeItem(previous)
    return key
  },
  reassertUnsynced(userId: number, docId: string) {
    const key = unsyncedKey(userId, docId)
    if (localStorage.getItem(key) === null) localStorage.setItem(key, TRACKED)
  },
  acknowledgeUnsynced(userId: number, docId: string, covered: (proof: string, key: string) => boolean, legacy: string | null) {
    for (const key of revisionKeys(userId, docId)) {
      const proof = localStorage.getItem(key)
      if (proof !== null && covered(proof, key)) localStorage.removeItem(key)
    }
    const key = unsyncedKey(userId, docId)
    const mark = localStorage.getItem(key)
    if (revisionKeys(userId, docId).length === 0 && (mark === TRACKED || mark === legacy)) {
      localStorage.removeItem(key)
    }
  },
  isUnsyncedKey: (key: string, userId: number, docId: string) =>
    key === unsyncedKey(userId, docId) || key.startsWith(revisionPrefix(userId, docId)),
  isProfileKey: (key: string) => key === ME,
  legacyUnsynced: (userId: number, docId: string) => {
    const mark = localStorage.getItem(unsyncedKey(userId, docId))
    return mark === TRACKED ? null : mark
  },
  isUnsynced: (userId: number, docId: string) =>
    localStorage.getItem(unsyncedKey(userId, docId)) !== null || revisionKeys(userId, docId).length > 0,
  /** Whether anyone has unsynced edits on this device, and the titles of this user's documents. */
  unsynced(userId: number): { any: boolean; titles: string[] } {
    const keys = Object.keys(localStorage)
    const shared = keys.filter((key) => key.startsWith(UNSYNCED))
    const revisions = keys.filter((key) => key.startsWith(REVISIONS))
    const own = `${UNSYNCED}${userId}:`
    const ownRevisions = `${REVISIONS}${userId}:`
    const ids = new Set(shared.filter((key) => key.startsWith(own)).map((key) => key.slice(own.length)))
    for (const key of revisions) {
      if (!key.startsWith(ownRevisions)) continue
      try {
        ids.add(decodeURIComponent(key.slice(ownRevisions.length).split(':')[0]))
      } catch {
        // The malformed mark remains in the unsynced check without a title.
      }
    }
    const titles = [...ids]
      .map((id) => read(docKey(userId, id), isDoc)?.title)
      .filter((t) => t !== undefined)
    return { any: shared.length > 0 || revisions.length > 0, titles }
  },
  clear() {
    for (const k of Object.keys(localStorage)) if (k.startsWith(PREFIX)) localStorage.removeItem(k)
  },
}
