import { ApiError, createHttpClient, type HttpClientOptions } from './http'
import type { Credentials, DocumentInfo, Member, MemberRole, User } from './types'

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
  }
}
