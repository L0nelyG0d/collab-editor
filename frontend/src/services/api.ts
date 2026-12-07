import { fromBase64, toBase64 } from '../lib/base64'
import { ApiError, createHttpClient, type HttpClientOptions } from './http'
import type { AccessRequest, Credentials, DocumentInfo, LinkRole, Member, MemberRole, User, Version, VersionWithState } from './types'

/** Every REST call the app makes goes through this interface. */
export interface ApiService {
  register(credentials: Credentials): Promise<User>
  login(credentials: Credentials): Promise<User>
  logout(): Promise<void>
  /** The signed-in user, or null when there is no valid session. */
  me(): Promise<User | null>

  listDocuments(): Promise<DocumentInfo[]>
  createDocument(title: string): Promise<DocumentInfo>
  getDocument(id: string): Promise<DocumentInfo>
  renameDocument(id: string, title: string): Promise<DocumentInfo>
  deleteDocument(id: string): Promise<void>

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

    async listDocuments() {
      const res = await http.request<{ documents: DocumentInfo[] }>('GET', '/api/documents')
      return res.documents
    },
    createDocument: (title) => http.request<DocumentInfo>('POST', '/api/documents', { title }),
    getDocument: (id) => http.request<DocumentInfo>('GET', doc(id)),
    renameDocument: (id, title) => http.request<DocumentInfo>('PATCH', doc(id), { title }),
    deleteDocument: (id) => http.request<void>('DELETE', doc(id)),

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
