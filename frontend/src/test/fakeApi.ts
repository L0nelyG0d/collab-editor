import type { WebSocketFactory } from '../collab/provider'
import type { ApiService, ListOptions } from '../services/api'
import { ApiError } from '../services/http'
import type { Services } from '../services/ServicesContext'
import type { AccessRequest, Credentials, DocumentInfo, DocumentPage, LinkRole, Member, MemberRole, Role, User, Version, VersionWithState } from '../services/types'
import { FakeWebSocket } from './fakeSync'
import { MemoryDocStore } from './memoryDocStore'
import type { LocalDocStore } from '../collab/localStore'

interface StoredDoc {
  id: string
  title: string
  owner: string
  members: Map<string, Exclude<Role, 'owner'>>
  /** Who added each member, and when. */
  added: Map<string, { by: string | null; at: string }>
  linkRole: LinkRole | null
  /** Pending access requests: username -> when. */
  requests: Map<string, string>
  versions: VersionWithState[]
  createdAt: string
  updatedAt: string
  /** Set while the document is in its owner's trash. */
  trashedAt: string | null
}

/**
 * A small in-memory backend that follows the REST rules in _docs/plan.md,
 * for page tests. `failNext` makes the next call to a method fail.
 */
export class FakeApi implements ApiService {
  users = new Map<string, { id: number; password: string }>()
  docs = new Map<string, StoredDoc>()
  session: string | null = null
  private nextUserId = 1
  private nextDocId = 1
  private nextVersionId = 1
  private clock = Date.parse('2026-12-01T10:00:00Z')
  private failures = new Map<keyof ApiService, ApiError>()
  private expiredListeners = new Set<() => void>()
  /** Calls in order, for asserting what the UI sent. */
  calls: { method: keyof ApiService; args: unknown[] }[] = []

  failNext(method: keyof ApiService, status: number, message = 'failed') {
    this.failures.set(method, new ApiError(status, message))
  }

  /** Seeds a user and optionally signs them in. */
  addUser(username: string, password = 'password123', signIn = false): User {
    const id = this.nextUserId++
    this.users.set(username, { id, password })
    if (signIn) this.session = username
    return { id, username }
  }

  addDoc(title: string, owner: string, members: Record<string, 'editor' | 'viewer'> = {}, updatedAt?: string): string {
    const id = `doc-${this.nextDocId++}`
    const ts = updatedAt ?? this.tick()
    this.docs.set(id, {
      id,
      title,
      owner,
      members: new Map(Object.entries(members)),
      added: new Map(Object.keys(members).map((m) => [m, { by: owner, at: ts }])),
      linkRole: null,
      requests: new Map(),
      versions: [],
      createdAt: ts,
      updatedAt: ts,
      trashedAt: null,
    })
    return id
  }

  /** Seeds a trashed document. */
  addTrashed(title: string, owner: string, trashedAt?: string): string {
    const id = this.addDoc(title, owner)
    this.docs.get(id)!.trashedAt = trashedAt ?? this.tick()
    return id
  }

  /** A 401 that arrives late, from a request sent before the current session began. */
  async staleUnauthorized() {
    this.expiredListeners.forEach((l) => l())
  }

  /** Simulates the server dropping the session; the next authenticated call gets 401. */
  expireSession() {
    this.session = null
  }

  /** Services backed by this fake; sockets never open unless a factory is given. */
  services(createSocket: WebSocketFactory = (url) => new FakeWebSocket(url), localStore: LocalDocStore = new MemoryDocStore()): Services {
    return {
      api: this,
      createSocket,
      localStore,
      onSessionExpired: (l) => {
        this.expiredListeners.add(l)
        return () => this.expiredListeners.delete(l)
      },
    }
  }

  private tick(): string {
    this.clock += 60_000
    return new Date(this.clock).toISOString()
  }

  /** While true every call fails like an unreachable server. */
  offline = false

  private begin(method: keyof ApiService, args: unknown[]) {
    this.calls.push({ method, args })
    if (this.offline) throw new ApiError(0, 'network error')
    const failure = this.failures.get(method)
    if (failure) {
      this.failures.delete(method)
      throw failure
    }
  }

  private requireUser(): string {
    if (!this.session) {
      this.expiredListeners.forEach((l) => l())
      throw new ApiError(401, 'unauthorized')
    }
    return this.session
  }

  /** plan.md: owner, else the most permissive of membership and the link role. */
  private roleOf(doc: StoredDoc, username: string): Role | null {
    if (doc.owner === username) return 'owner'
    const member = doc.members.get(username) ?? null
    if (member === 'editor' || doc.linkRole === 'editor') return 'editor'
    return member ?? doc.linkRole
  }

  private viaLink(doc: StoredDoc, username: string): boolean {
    if (doc.owner === username) return false
    const member = doc.members.get(username)
    return !member || (member === 'viewer' && doc.linkRole === 'editor')
  }

  private view(doc: StoredDoc, username: string): DocumentInfo {
    const role = this.roleOf(doc, username)!
    const { id, title, owner, createdAt, updatedAt, linkRole, trashedAt } = doc
    return { id, title, owner, role, linkRole, viaLink: this.viaLink(doc, username), createdAt, updatedAt, trashedAt }
  }

  private find(id: string): { doc: StoredDoc; user: string; role: Role } {
    const user = this.requireUser()
    const doc = this.docs.get(id)
    const role = doc && this.roleOf(doc, user)
    // A trashed document answers 404 to everyone, its owner included.
    if (!doc || !role || doc.trashedAt) throw new ApiError(404, 'not found')
    return { doc, user, role }
  }

  /** The caller's own document, in the trash or not. */
  private findOwned(id: string): StoredDoc {
    const user = this.requireUser()
    const doc = this.docs.get(id)
    if (!doc || (doc.trashedAt ? doc.owner !== user : !this.roleOf(doc, user))) throw new ApiError(404, 'not found')
    if (doc.owner !== user) throw new ApiError(403, 'forbidden')
    return doc
  }

  async register(c: Credentials): Promise<User> {
    this.begin('register', [c])
    if (!/^[a-z0-9_-]{3,32}$/.test(c.username)) throw new ApiError(400, 'invalid username')
    if (c.password.length < 8) throw new ApiError(400, 'password too short')
    if (this.users.has(c.username)) throw new ApiError(409, 'username taken')
    return this.addUser(c.username, c.password, true)
  }

  async login(c: Credentials): Promise<User> {
    this.begin('login', [c])
    const u = this.users.get(c.username)
    if (!u || u.password !== c.password) throw new ApiError(401, 'invalid credentials')
    this.session = c.username
    return { id: u.id, username: c.username }
  }

  async logout(): Promise<void> {
    this.begin('logout', [])
    this.session = null
  }

  async me(): Promise<User | null> {
    this.begin('me', [])
    if (!this.session) return null
    return { id: this.users.get(this.session)!.id, username: this.session }
  }

  async listDocuments(options: ListOptions = {}): Promise<DocumentPage> {
    this.begin('listDocuments', [options])
    const user = this.requireUser()
    const limit = options.limit ?? 50
    if (!Number.isInteger(limit) || limit < 1 || limit > 100) throw new ApiError(400, 'limit must be a whole number from 1 to 100')
    const q = (options.q ?? '').trim().toLowerCase()
    if ([...q].length > 100) throw new ApiError(400, 'search must be at most 100 characters')
    // Like the server: the sort key of each row, compared as a keyset; trash by trashedAt.
    const key = (d: DocumentInfo): string[] => (options.trashed ? [d.trashedAt!, '', d.id] : [d.updatedAt, d.createdAt, d.id])
    const before = (a: string[], b: string[]) => {
      for (let i = 0; i < 2; i++) if (a[i] !== b[i]) return a[i] > b[i]
      return a[2] < b[2]
    }
    const docs = [...this.docs.values()]
      .filter((d) =>
        options.trashed
          ? d.owner === user && d.trashedAt
          : // Link visitors are not members: their dashboard does not list the document.
            !d.trashedAt && (d.owner === user || d.members.has(user)) && d.title.toLowerCase().includes(q),
      )
      .map((d) => this.view(d, user))
      .sort((a, b) => (before(key(a), key(b)) ? -1 : 1))
    const scope = JSON.stringify([user, !!options.trashed, options.trashed ? '' : q])
    let rest = docs
    if (options.cursor !== undefined) {
      let after: string[]
      try {
        const parsed = JSON.parse(options.cursor) as { scope: string; key: string[] }
        if (parsed.scope !== scope) throw new Error('foreign cursor')
        after = parsed.key
      } catch {
        throw new ApiError(400, 'cursor is invalid or belongs to another listing; start again without it')
      }
      rest = docs.filter((d) => before(after, key(d)))
    }
    const page = rest.slice(0, limit)
    const nextCursor = rest.length > limit ? JSON.stringify({ scope, key: key(page[page.length - 1]) }) : null
    return { documents: page, nextCursor }
  }

  async createDocument(title: string): Promise<DocumentInfo> {
    this.begin('createDocument', [title])
    const user = this.requireUser()
    const t = title.trim()
    if (!t || t.length > 200) throw new ApiError(400, 'invalid title')
    return this.view(this.docs.get(this.addDoc(t, user))!, user)
  }

  async getDocument(id: string): Promise<DocumentInfo> {
    this.begin('getDocument', [id])
    const { doc, user } = this.find(id)
    return this.view(doc, user)
  }

  async renameDocument(id: string, title: string): Promise<DocumentInfo> {
    this.begin('renameDocument', [id, title])
    const { doc, user, role } = this.find(id)
    const t = title.trim()
    if (!t || t.length > 200) throw new ApiError(400, 'invalid title')
    if (role === 'viewer') throw new ApiError(403, 'forbidden')
    doc.title = t
    doc.updatedAt = this.tick()
    return this.view(doc, user)
  }

  async deleteDocument(id: string, options: { permanent?: boolean } = {}): Promise<void> {
    this.begin('deleteDocument', [id, options])
    const doc = this.findOwned(id)
    if (options.permanent) this.docs.delete(doc.id)
    else if (doc.trashedAt) throw new ApiError(404, 'not found')
    else doc.trashedAt = this.tick()
  }

  async restoreDocument(id: string): Promise<DocumentInfo> {
    this.begin('restoreDocument', [id])
    const doc = this.findOwned(id)
    if (!doc.trashedAt) throw new ApiError(409, 'document is not in the trash')
    doc.trashedAt = null
    return this.view(doc, doc.owner)
  }

  async duplicateDocument(id: string): Promise<DocumentInfo> {
    this.begin('duplicateDocument', [id])
    const { doc, user } = this.find(id)
    const copy = this.addDoc([...`Copy of ${doc.title}`].slice(0, 200).join(''), user)
    return this.view(this.docs.get(copy)!, user)
  }

  async listMembers(id: string): Promise<Member[]> {
    this.begin('listMembers', [id])
    const { doc } = this.find(id)
    const members = [...doc.members.entries()]
      .map(([username, role]) => ({ username, role, addedBy: doc.added.get(username)?.by ?? null, addedAt: doc.added.get(username)?.at ?? null }) as Member)
      .sort((a, b) => a.username.localeCompare(b.username))
    return [{ username: doc.owner, role: 'owner', addedBy: null, addedAt: null }, ...members]
  }

  async setMember(id: string, username: string, role: MemberRole): Promise<Member> {
    this.begin('setMember', [id, username, role])
    const { doc, role: mine } = this.find(id)
    if (mine !== 'owner') throw new ApiError(403, 'only the owner can share a document')
    if (role !== 'editor' && role !== 'viewer') throw new ApiError(400, 'role must be editor or viewer')
    if (username === doc.owner) throw new ApiError(400, 'the owner already has full access')
    if (!this.users.has(username)) throw new ApiError(404, 'user not found')
    const user = this.session!
    if (!doc.members.has(username)) doc.added.set(username, { by: user, at: this.tick() })
    doc.members.set(username, role)
    doc.requests.delete(username)
    const a = doc.added.get(username)!
    return { username, role, addedBy: a.by, addedAt: a.at }
  }

  async removeMember(id: string, username: string): Promise<void> {
    this.begin('removeMember', [id, username])
    const { doc, user, role } = this.find(id)
    if (role !== 'owner' && username !== user) throw new ApiError(403, 'only the owner can remove other members')
    if (username === doc.owner) throw new ApiError(403, 'the owner cannot be removed')
    if (!doc.members.delete(username)) throw new ApiError(404, 'member not found')
  }

  /** Seeds a saved version. */
  addVersion(docId: string, name: string, author: string, state: Uint8Array): number {
    const v = { id: this.nextVersionId++, name, author, createdAt: this.tick(), state }
    this.docs.get(docId)!.versions.unshift(v)
    return v.id
  }

  async listVersions(id: string): Promise<Version[]> {
    this.begin('listVersions', [id])
    const { doc } = this.find(id)
    return doc.versions.map(({ id, name, author, createdAt }) => ({ id, name, author, createdAt }))
  }

  async saveVersion(id: string, name: string, state: Uint8Array): Promise<Version> {
    this.begin('saveVersion', [id, name, state])
    const { doc, user, role } = this.find(id)
    if (role === 'viewer') throw new ApiError(403, 'viewers cannot save versions')
    const n = name.trim()
    // Characters as the server counts them (code points), not UTF-16 units.
    if (!n || [...n].length > 200) throw new ApiError(400, 'name must be 1 to 200 characters')
    if (state.length === 0) throw new ApiError(400, 'state is required')
    if (state.length > 8 << 20) throw new ApiError(413, 'state too large')
    const v = { id: this.nextVersionId++, name: n, author: user, createdAt: this.tick(), state }
    doc.versions.unshift(v)
    return { id: v.id, name: v.name, author: v.author, createdAt: v.createdAt }
  }

  async getVersion(id: string, versionId: number): Promise<VersionWithState> {
    this.begin('getVersion', [id, versionId])
    const { doc } = this.find(id)
    const v = doc.versions.find((x) => x.id === versionId)
    if (!v) throw new ApiError(404, 'version not found')
    return { ...v }
  }

  async deleteVersion(id: string, versionId: number): Promise<void> {
    this.begin('deleteVersion', [id, versionId])
    const { doc, user, role } = this.find(id)
    const i = doc.versions.findIndex((x) => x.id === versionId)
    if (i < 0) throw new ApiError(404, 'version not found')
    if (role !== 'owner' && !(role === 'editor' && doc.versions[i].author === user)) {
      throw new ApiError(403, 'you cannot delete this version')
    }
    doc.versions.splice(i, 1)
  }

  /** Seeds a pending request. */
  addRequest(docId: string, username: string) {
    this.docs.get(docId)!.requests.set(username, this.tick())
  }

  private ownerDoc(id: string) {
    const found = this.find(id)
    if (found.role !== 'owner') throw new ApiError(403, 'only the owner can do that')
    return found
  }

  async setLinkAccess(id: string, role: LinkRole | 'none'): Promise<DocumentInfo> {
    this.begin('setLinkAccess', [id, role])
    const { doc, user } = this.ownerDoc(id)
    if (role !== 'none' && role !== 'viewer' && role !== 'editor') throw new ApiError(400, 'role must be viewer, editor or none')
    doc.linkRole = role === 'none' ? null : role
    return this.view(doc, user)
  }

  async requestAccess(id: string): Promise<void> {
    this.begin('requestAccess', [id])
    const user = this.requireUser()
    const doc = this.docs.get(id)
    // Always 202; stored only for an existing document the caller is not in.
    if (doc && doc.owner !== user && !doc.members.has(user)) doc.requests.set(user, this.tick())
  }

  async listAccessRequests(id: string): Promise<AccessRequest[]> {
    this.begin('listAccessRequests', [id])
    const { doc } = this.ownerDoc(id)
    return [...doc.requests.entries()]
      .map(([username, requestedAt]) => ({ username, requestedAt }))
      .sort((a, b) => a.requestedAt.localeCompare(b.requestedAt))
  }

  async approveAccessRequest(id: string, username: string, role: MemberRole): Promise<Member> {
    this.begin('approveAccessRequest', [id, username, role])
    const { doc } = this.ownerDoc(id)
    if (role !== 'editor' && role !== 'viewer') throw new ApiError(400, 'role must be editor or viewer')
    if (!doc.requests.has(username)) throw new ApiError(404, 'request not found')
    doc.requests.delete(username)
    doc.members.set(username, role)
    const at = this.tick()
    doc.added.set(username, { by: this.session, at })
    return { username, role, addedBy: this.session, addedAt: at }
  }

  async denyAccessRequest(id: string, username: string): Promise<void> {
    this.begin('denyAccessRequest', [id, username])
    const { doc } = this.ownerDoc(id)
    if (!doc.requests.delete(username)) throw new ApiError(404, 'request not found')
  }

  async transferOwnership(id: string, username: string): Promise<DocumentInfo> {
    this.begin('transferOwnership', [id, username])
    const { doc, user } = this.ownerDoc(id)
    if (!doc.members.has(username)) throw new ApiError(400, 'the new owner must be a member')
    doc.members.delete(username)
    doc.added.delete(username)
    doc.owner = username
    doc.members.set(user, 'editor')
    doc.added.set(user, { by: username, at: this.tick() })
    return this.view(doc, user)
  }
}
