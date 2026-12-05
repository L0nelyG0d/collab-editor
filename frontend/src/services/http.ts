/** An error the API returned (`{"error":"<message>"}`) or a network failure (status 0). */
export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }

  get isNetworkError(): boolean {
    return this.status === 0
  }
}

export type FetchLike = (input: string, init?: RequestInit) => Promise<Response>

export interface HttpClientOptions {
  fetch?: FetchLike
  /** Prefix for every path, '' in the browser (same origin, via the Vite proxy in dev). */
  baseUrl?: string
  /** Called when a request other than the auth calls gets 401: the session has expired. */
  onUnauthorized?: () => void
}

export type Method = 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE'

export interface HttpClient {
  request<T>(method: Method, path: string, body?: unknown, opts?: { authCall?: boolean }): Promise<T>
}

export function createHttpClient(options: HttpClientOptions = {}): HttpClient {
  const doFetch: FetchLike = options.fetch ?? ((input, init) => globalThis.fetch(input, init))
  const baseUrl = options.baseUrl ?? ''

  return {
    async request<T>(method: Method, path: string, body?: unknown, opts?: { authCall?: boolean }): Promise<T> {
      const init: RequestInit = { method, credentials: 'same-origin', headers: { Accept: 'application/json' } }
      if (body !== undefined) {
        // The backend rejects writing requests with a body unless they are JSON.
        init.headers = { ...init.headers, 'Content-Type': 'application/json' }
        init.body = JSON.stringify(body)
      }

      let res: Response
      try {
        res = await doFetch(baseUrl + path, init)
      } catch {
        throw new ApiError(0, 'network error')
      }

      if (res.status === 401 && !opts?.authCall) options.onUnauthorized?.()

      if (!res.ok) {
        throw new ApiError(res.status, await readErrorMessage(res))
      }
      if (res.status === 204) return undefined as T
      const text = await res.text()
      return (text ? JSON.parse(text) : undefined) as T
    },
  }
}

async function readErrorMessage(res: Response): Promise<string> {
  try {
    const data: unknown = await res.json()
    if (data && typeof data === 'object' && 'error' in data && typeof data.error === 'string') {
      return data.error
    }
  } catch {
    // Not JSON (e.g. a proxy error page); fall through.
  }
  return res.statusText || `HTTP ${res.status}`
}
