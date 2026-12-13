import { fromBase64, toBase64 } from '../lib/base64'
import { ApiError, createHttpClient, type HttpClientOptions } from './http'
import type { operations } from './openapi.generated'
import type { AccessRequest, Credentials, DocumentInfo, DocumentPage, LinkRole, Member, MemberRole, User, Version, VersionWithState } from './types'

/** Every REST call the app makes goes through this interface. */
export interface ApiService {
  register(credentials: Credentials): Promise<User>
  login(credentials: Credentials): Promise<User>
  logout(): Promise<void>
  /** The signed-in user, or null when there is no valid session. */
  me(): Promise<User | null>

  /**
   * One page of the documents the caller owns or is a member of; `q` searches titles, `trashed` lists the
   * caller's trash instead. Pass the page's `nextCursor` (with the same `q` and `trashed`) for the next page;
   * it is null on the last page.
   */
  listDocuments(options?: ListOptions): Promise<DocumentPage>
  createDocument(title: string): Promise<DocumentInfo>
  getDocument(id: string): Promise<DocumentInfo>
  renameDocument(id: string, title: string): Promise<DocumentInfo>
  /** Owner: moves the document to the trash, or deletes it for good with `permanent`. */
  deleteDocument(id: string, options?: { permanent?: boolean }): Promise<void>
  /** Owner: takes a document out of the trash (409 if it is not there). */
  restoreDocument(id: string): Promise<DocumentInfo>
  /** Anyone who can read: a copy owned by the caller, titled "Copy of <title>". */
  duplicateDocument(id: string): Promise<DocumentInfo>

  /** Owner first, then members by username. Any member may list. */
  listMembers(id: string): Promise<Member[]>
  /** Owner only: add a member or change their role. */
  setMember(id: string, username: string, role: MemberRole): Promise<Member>
  /** The owner removes anyone else; a member may remove themself (leave). */
  removeMember(id: string, username: string): Promise<void>

  /** Newest first, without states. */
  listVersions(id: string): Promise<Version[]>
  /** Owner and editors: save `state` (a full Yjs update) under `name`. */
  saveVersion(id: string, name: string, state: Uint8Array): Promise<Version>
  getVersion(id: string, versionId: number): Promise<VersionWithState>
  /** The owner deletes any version, an editor only the ones they saved (403 otherwise). */
  deleteVersion(id: string, versionId: number): Promise<void>

  /** Owner: general access by link ('none' makes the document restricted). */
  setLinkAccess(id: string, role: LinkRole | 'none'): Promise<DocumentInfo>
  /** Ask the owner for access. Always succeeds (202), so it reveals nothing about the document. */
  requestAccess(id: string): Promise<void>
  /** Owner: pending requests, oldest first. */
  listAccessRequests(id: string): Promise<AccessRequest[]>
  approveAccessRequest(id: string, username: string, role: MemberRole): Promise<Member>
  denyAccessRequest(id: string, username: string): Promise<void>
  /** Owner: hand the document to an existing member; returns it as the caller now sees it (as an editor). */
  transferOwnership(id: string, username: string): Promise<DocumentInfo>
}

export interface ListOptions {
  /** Title search (trimmed, case-insensitive, at most 100 characters). */
  q?: string
  /** List the caller's trashed documents instead. */
  trashed?: boolean
  /** Page size, 1 to 100 (the server's default is 50). */
  limit?: number
  /** The previous page's `nextCursor`: continue after that page. */
  cursor?: string
}

/** The wire shape of one page of GET /api/documents. */
type ListDocumentsResponse = operations['listDocuments']['responses'][200]['content']['application/json']

export function createHttpApi(options: HttpClientOptions = {}): ApiService {
  const http = createHttpClient(options)
  const doc = (id: string) => `/api/documents/${encodeURIComponent(id)}`

  return {
    register: (c) => http.request<User>('POST', '/api/register', c, { authCall: true }),
    login: (c) => http.request<User>('POST', '/api/login', c, { authCall: true }),
    logout: () => http.request<void>('POST', '/api/logout', undefined, { authCall: true }),
    async me() {
      try {
        return await http.request<User>('GET', '/api/me', undefined, { authCall: true })
      } catch (err) {
        if (err instanceof ApiError && err.status === 401) return null
        throw err
      }
    },

    async listDocuments(options = {}) {
      const params = new URLSearchParams()
      if (options.q) params.set('q', options.q)
      if (options.trashed) params.set('trashed', '1')
      if (options.limit !== undefined) params.set('limit', String(options.limit))
      if (options.cursor) params.set('cursor', options.cursor)
      const query = params.toString()
      const res = await http.request<ListDocumentsResponse>('GET', `/api/documents${query ? `?${query}` : ''}`)
      return { documents: res.documents, nextCursor: res.next_cursor ?? null }
    },
    createDocument: (title) => http.request<DocumentInfo>('POST', '/api/documents', { title }),
    getDocument: (id) => http.request<DocumentInfo>('GET', doc(id)),
    renameDocument: (id, title) => http.request<DocumentInfo>('PATCH', doc(id), { title }),
    deleteDocument: (id, options = {}) => http.request<void>('DELETE', `${doc(id)}${options.permanent ? '?permanent=1' : ''}`),
    restoreDocument: (id) => http.request<DocumentInfo>('POST', `${doc(id)}/restore`),
    duplicateDocument: (id) => http.request<DocumentInfo>('POST', `${doc(id)}/duplicate`),

    async listMembers(id) {
      const res = await http.request<{ members: Member[] }>('GET', `${doc(id)}/members`)
      return res.members
    },
    setMember: (id, username, role) =>
      http.request<Member>('PUT', `${doc(id)}/members/${encodeURIComponent(username)}`, { role }),
    removeMember: (id, username) => http.request<void>('DELETE', `${doc(id)}/members/${encodeURIComponent(username)}`),

    async listVersions(id) {
      const res = await http.request<{ versions: Version[] }>('GET', `${doc(id)}/versions`)
      return res.versions
    },
    // The API carries states as standard base64.
    saveVersion: (id, name, state) => http.request<Version>('POST', `${doc(id)}/versions`, { name, state: toBase64(state) }),
    async getVersion(id, versionId) {
      const v = await http.request<Version & { state: string }>('GET', `${doc(id)}/versions/${encodeURIComponent(String(versionId))}`)
      return { ...v, state: fromBase64(v.state) }
    },
    deleteVersion: (id, versionId) => http.request<void>('DELETE', `${doc(id)}/versions/${encodeURIComponent(String(versionId))}`),

    setLinkAccess: (id, role) => http.request<DocumentInfo>('PUT', `${doc(id)}/link-access`, { role }),
    requestAccess: (id) => http.request<void>('POST', `${doc(id)}/access-requests`),
    async listAccessRequests(id) {
      const res = await http.request<{ requests: AccessRequest[] }>('GET', `${doc(id)}/access-requests`)
      return res.requests
    },
    approveAccessRequest: (id, username, role) =>
      http.request<Member>('POST', `${doc(id)}/access-requests/${encodeURIComponent(username)}/approve`, { role }),
    denyAccessRequest: (id, username) =>
      http.request<void>('DELETE', `${doc(id)}/access-requests/${encodeURIComponent(username)}`),
    transferOwnership: (id, username) => http.request<DocumentInfo>('POST', `${doc(id)}/transfer`, { username }),
  }
}
