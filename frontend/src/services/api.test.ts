import { describe, expect, it, vi } from 'vitest'
import { createHttpApi } from './api'
import { ApiError, type FetchLike } from './http'

interface Sent {
  url: string
  method: string
  headers: Record<string, string>
  body: unknown
  credentials?: RequestCredentials
}

/** A tiny local "server": records each request and answers from a handler. */
function fakeFetch(respond: (req: Sent) => Response | Promise<Response>) {
  const sent: Sent[] = []
  const fetch: FetchLike = async (url, init = {}) => {
    const req: Sent = {
      url,
      method: init.method ?? 'GET',
      headers: (init.headers ?? {}) as Record<string, string>,
      body: init.body === undefined ? undefined : JSON.parse(init.body as string),
      credentials: init.credentials,
    }
    sent.push(req)
    return respond(req)
  }
  return { fetch, sent }
}

const json = (status: number, data: unknown) =>
  new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } })

const doc = {
  id: 'a1',
  title: 'Plan',
  owner: 'amara',
  role: 'owner',
  linkRole: null,
  viaLink: false,
  createdAt: '2026-12-01T10:00:00Z',
  updatedAt: '2026-12-01T10:00:00Z',
  trashedAt: null,
}

describe('createHttpApi requests', () => {
  it.each([
    {
      name: 'register',
      call: (api: ReturnType<typeof createHttpApi>) => api.register({ username: 'amara', password: 'password1' }),
      method: 'POST',
      url: '/api/register',
      body: { username: 'amara', password: 'password1' },
      reply: json(201, { id: 1, username: 'amara' }),
      result: { id: 1, username: 'amara' },
    },
    {
      name: 'login',
      call: (api: ReturnType<typeof createHttpApi>) => api.login({ username: 'amara', password: 'password1' }),
      method: 'POST',
      url: '/api/login',
      body: { username: 'amara', password: 'password1' },
      reply: json(200, { id: 1, username: 'amara' }),
      result: { id: 1, username: 'amara' },
    },
    {
      name: 'logout',
      call: (api: ReturnType<typeof createHttpApi>) => api.logout(),
      method: 'POST',
      url: '/api/logout',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'me',
      call: (api: ReturnType<typeof createHttpApi>) => api.me(),
      method: 'GET',
      url: '/api/me',
      body: undefined,
      reply: json(200, { id: 1, username: 'amara' }),
      result: { id: 1, username: 'amara' },
    },
    {
      name: 'listDocuments',
      call: (api: ReturnType<typeof createHttpApi>) => api.listDocuments(),
      method: 'GET',
      url: '/api/documents',
      body: undefined,
      reply: json(200, { documents: [doc] }),
      result: { documents: [doc], nextCursor: null },
    },
    {
      name: 'listDocuments passes the page size and cursor and returns next_cursor',
      call: (api: ReturnType<typeof createHttpApi>) => api.listDocuments({ q: 'plan', limit: 20, cursor: 'k+/=.s' }),
      method: 'GET',
      url: '/api/documents?q=plan&limit=20&cursor=k%2B%2F%3D.s',
      body: undefined,
      reply: json(200, { documents: [doc], next_cursor: 'next.sig' }),
      result: { documents: [doc], nextCursor: 'next.sig' },
    },
    {
      name: 'createDocument',
      call: (api: ReturnType<typeof createHttpApi>) => api.createDocument('Plan'),
      method: 'POST',
      url: '/api/documents',
      body: { title: 'Plan' },
      reply: json(201, doc),
      result: doc,
    },
    {
      name: 'getDocument escapes the id',
      call: (api: ReturnType<typeof createHttpApi>) => api.getDocument('a/1'),
      method: 'GET',
      url: '/api/documents/a%2F1',
      body: undefined,
      reply: json(200, doc),
      result: doc,
    },
    {
      name: 'renameDocument',
      call: (api: ReturnType<typeof createHttpApi>) => api.renameDocument('a1', 'New'),
      method: 'PATCH',
      url: '/api/documents/a1',
      body: { title: 'New' },
      reply: json(200, { ...doc, title: 'New' }),
      result: { ...doc, title: 'New' },
    },
    {
      name: 'listDocuments with a title search',
      call: (api: ReturnType<typeof createHttpApi>) => api.listDocuments({ q: 'plan & co' }),
      method: 'GET',
      url: '/api/documents?q=plan+%26+co',
      body: undefined,
      reply: json(200, { documents: [doc] }),
      result: { documents: [doc], nextCursor: null },
    },
    {
      name: 'listDocuments from the trash',
      call: (api: ReturnType<typeof createHttpApi>) => api.listDocuments({ trashed: true }),
      method: 'GET',
      url: '/api/documents?trashed=1',
      body: undefined,
      reply: json(200, { documents: [{ ...doc, trashedAt: '2026-12-02T10:00:00Z' }] }),
      result: { documents: [{ ...doc, trashedAt: '2026-12-02T10:00:00Z' }], nextCursor: null },
    },
    {
      name: 'deleteDocument for good',
      call: (api: ReturnType<typeof createHttpApi>) => api.deleteDocument('a1', { permanent: true }),
      method: 'DELETE',
      url: '/api/documents/a1?permanent=1',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'restoreDocument',
      call: (api: ReturnType<typeof createHttpApi>) => api.restoreDocument('a1'),
      method: 'POST',
      url: '/api/documents/a1/restore',
      body: undefined,
      reply: json(200, doc),
      result: doc,
    },
    {
      name: 'duplicateDocument',
      call: (api: ReturnType<typeof createHttpApi>) => api.duplicateDocument('a1'),
      method: 'POST',
      url: '/api/documents/a1/duplicate',
      body: undefined,
      reply: json(201, { ...doc, id: 'b2', title: 'Copy of Plan' }),
      result: { ...doc, id: 'b2', title: 'Copy of Plan' },
    },
    {
      name: 'deleteDocument (to the trash)',
      call: (api: ReturnType<typeof createHttpApi>) => api.deleteDocument('a1'),
      method: 'DELETE',
      url: '/api/documents/a1',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'listMembers',
      call: (api: ReturnType<typeof createHttpApi>) => api.listMembers('a1'),
      method: 'GET',
      url: '/api/documents/a1/members',
      body: undefined,
      reply: json(200, { members: [{ username: 'amara', role: 'owner', addedBy: null, addedAt: null }, { username: 'tomas', role: 'editor', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' }] }),
      result: [{ username: 'amara', role: 'owner', addedBy: null, addedAt: null }, { username: 'tomas', role: 'editor', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' }],
    },
    {
      name: 'setMember escapes the username',
      call: (api: ReturnType<typeof createHttpApi>) => api.setMember('a1', 'to/mas', 'viewer'),
      method: 'PUT',
      url: '/api/documents/a1/members/to%2Fmas',
      body: { role: 'viewer' },
      reply: json(200, { username: 'to/mas', role: 'viewer', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' }),
      result: { username: 'to/mas', role: 'viewer', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' },
    },
    {
      name: 'removeMember',
      call: (api: ReturnType<typeof createHttpApi>) => api.removeMember('a1', 'tomas'),
      method: 'DELETE',
      url: '/api/documents/a1/members/tomas',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'listVersions',
      call: (api: ReturnType<typeof createHttpApi>) => api.listVersions('a1'),
      method: 'GET',
      url: '/api/documents/a1/versions',
      body: undefined,
      reply: json(200, { versions: [{ id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z' }] }),
      result: [{ id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z' }],
    },
    {
      name: 'saveVersion sends the state as standard base64',
      call: (api: ReturnType<typeof createHttpApi>) => api.saveVersion('a1', 'Draft', new Uint8Array([0, 1, 2, 250, 251, 255])),
      method: 'POST',
      url: '/api/documents/a1/versions',
      body: { name: 'Draft', state: 'AAEC+vv/' },
      reply: json(201, { id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z' }),
      result: { id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z' },
    },
    {
      name: 'getVersion decodes the state',
      call: (api: ReturnType<typeof createHttpApi>) => api.getVersion('a1', 3),
      method: 'GET',
      url: '/api/documents/a1/versions/3',
      body: undefined,
      reply: json(200, { id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z', state: 'AAEC+vv/' }),
      result: { id: 3, name: 'Draft', author: 'amara', createdAt: '2026-12-01T10:00:00Z', state: new Uint8Array([0, 1, 2, 250, 251, 255]) },
    },
    {
      name: 'deleteVersion accepts 204 with no body',
      call: (api: ReturnType<typeof createHttpApi>) => api.deleteVersion('a1', 3),
      method: 'DELETE',
      url: '/api/documents/a1/versions/3',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'setLinkAccess',
      call: (api: ReturnType<typeof createHttpApi>) => api.setLinkAccess('a1', 'viewer'),
      method: 'PUT',
      url: '/api/documents/a1/link-access',
      body: { role: 'viewer' },
      reply: json(200, { ...doc, linkRole: 'viewer', viaLink: false }),
      result: { ...doc, linkRole: 'viewer', viaLink: false },
    },
    {
      name: 'requestAccess (always 202, no body)',
      call: (api: ReturnType<typeof createHttpApi>) => api.requestAccess('a1'),
      method: 'POST',
      url: '/api/documents/a1/access-requests',
      body: undefined,
      reply: new Response(null, { status: 202 }),
      result: undefined,
    },
    {
      name: 'listAccessRequests',
      call: (api: ReturnType<typeof createHttpApi>) => api.listAccessRequests('a1'),
      method: 'GET',
      url: '/api/documents/a1/access-requests',
      body: undefined,
      reply: json(200, { requests: [{ username: 'lena', requestedAt: '2026-12-07T10:00:00Z' }] }),
      result: [{ username: 'lena', requestedAt: '2026-12-07T10:00:00Z' }],
    },
    {
      name: 'approveAccessRequest',
      call: (api: ReturnType<typeof createHttpApi>) => api.approveAccessRequest('a1', 'lena', 'editor'),
      method: 'POST',
      url: '/api/documents/a1/access-requests/lena/approve',
      body: { role: 'editor' },
      reply: json(200, { username: 'lena', role: 'editor', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' }),
      result: { username: 'lena', role: 'editor', addedBy: 'amara', addedAt: '2026-12-07T10:05:00Z' },
    },
    {
      name: 'denyAccessRequest',
      call: (api: ReturnType<typeof createHttpApi>) => api.denyAccessRequest('a1', 'lena'),
      method: 'DELETE',
      url: '/api/documents/a1/access-requests/lena',
      body: undefined,
      reply: new Response(null, { status: 204 }),
      result: undefined,
    },
    {
      name: 'transferOwnership',
      call: (api: ReturnType<typeof createHttpApi>) => api.transferOwnership('a1', 'tomas'),
      method: 'POST',
      url: '/api/documents/a1/transfer',
      body: { username: 'tomas' },
      reply: json(200, { ...doc, owner: 'tomas', role: 'editor', linkRole: null, viaLink: false }),
      result: { ...doc, owner: 'tomas', role: 'editor', linkRole: null, viaLink: false },
    },
  ])('$name', async ({ call, method, url, body, reply, result }) => {
    const { fetch, sent } = fakeFetch(() => reply)
    const api = createHttpApi({ fetch })
    await expect(call(api)).resolves.toEqual(result)
    expect(sent).toHaveLength(1)
    expect(sent[0]).toMatchObject({ method, url, body, credentials: 'same-origin' })
    if (body !== undefined) expect(sent[0].headers['Content-Type']).toBe('application/json')
    else expect(sent[0].headers['Content-Type']).toBeUndefined()
  })
})

describe('createHttpApi errors', () => {
  it('surfaces the server error message and status', async () => {
    const { fetch } = fakeFetch(() => json(409, { error: 'username taken' }))
    const err = await createHttpApi({ fetch })
      .register({ username: 'amara', password: 'password1' })
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 409, message: 'username taken' })
  })

  it('falls back to the status text when the body is not JSON', async () => {
    const { fetch } = fakeFetch(() => new Response('<html>bad gateway</html>', { status: 502, statusText: 'Bad Gateway' }))
    await expect(createHttpApi({ fetch }).listDocuments()).rejects.toMatchObject({ status: 502, message: 'Bad Gateway' })
  })

  it('reports a network failure as status 0', async () => {
    const api = createHttpApi({ fetch: () => Promise.reject(new TypeError('Failed to fetch')) })
    const err = await api.listDocuments().catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect((err as ApiError).isNetworkError).toBe(true)
  })

  it('me() returns null without a session', async () => {
    const { fetch } = fakeFetch(() => json(401, { error: 'unauthorized' }))
    await expect(createHttpApi({ fetch }).me()).resolves.toBeNull()
  })

  it.each([
    { name: 'an authenticated call', call: (api: ReturnType<typeof createHttpApi>) => api.listDocuments(), expired: 1 },
    {
      name: 'a failed login (wrong password, not an expired session)',
      call: (api: ReturnType<typeof createHttpApi>) => api.login({ username: 'a', password: 'b' }),
      expired: 0,
    },
    { name: 'me()', call: (api: ReturnType<typeof createHttpApi>) => api.me(), expired: 0 },
  ])('401 on $name notifies session expiry $expired time(s)', async ({ call, expired }) => {
    const onUnauthorized = vi.fn()
    const { fetch } = fakeFetch(() => json(401, { error: 'unauthorized' }))
    await call(createHttpApi({ fetch, onUnauthorized })).catch(() => undefined)
    expect(onUnauthorized).toHaveBeenCalledTimes(expired)
  })
})
