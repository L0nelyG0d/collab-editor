import type { DocumentInfo, User } from '../services/types'

/**
 * What the app needs to reopen a document without a connection: who is
 * signed in and the document's title and role. Everything is under the
 * "collab:" prefix and is removed on log out.
 */
const PREFIX = 'collab:'
const ME = `${PREFIX}me`
const docKey = (userId: number, docId: string) => `${PREFIX}doc:${userId}:${docId}`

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
  saveDoc: (userId: number, d: DocumentInfo) => localStorage.setItem(docKey(userId, d.id), JSON.stringify(d)),
  loadDoc: (userId: number, docId: string) => withWireDefaults(read(docKey(userId, docId), isDoc)),
  forgetDoc: (userId: number, docId: string) => localStorage.removeItem(docKey(userId, docId)),
  clear() {
    for (const k of Object.keys(localStorage)) if (k.startsWith(PREFIX)) localStorage.removeItem(k)
  },
}
