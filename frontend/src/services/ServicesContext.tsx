import { createContext, useContext, type ReactNode } from 'react'
import { lazyLocalStore } from '../collab/lazyStore'
import type { LocalDocStore } from '../collab/localStore'
import type { WebSocketFactory } from '../collab/provider'
import { createHttpApi, type ApiService } from './api'

type Listener = () => void

/** Everything the UI needs from the outside world, injected so tests can swap in fakes. */
export interface Services {
  api: ApiService
  /** Subscribe to "the session expired" (a 401 on an authenticated call). Returns an unsubscribe function. */
  onSessionExpired(listener: Listener): () => void
  /** Opens a sync WebSocket (GET /api/documents/{id}/ws); see documentSocketUrl. */
  createSocket: WebSocketFactory
  /** Local copies of documents, so editing and reloading work offline. */
  localStore: LocalDocStore
}

export function createBrowserServices(): Services {
  const listeners = new Set<Listener>()
  const api = createHttpApi({ onUnauthorized: () => listeners.forEach((l) => l()) })
  return {
    api,
    onSessionExpired(listener) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    createSocket: (url) => new WebSocket(url),
    localStore: lazyLocalStore(() => import('../collab/indexedDbStore').then((m) => m.createIndexedDbStore())),
  }
}

const ServicesContext = createContext<Services | null>(null)

export function ServicesProvider({ services, children }: { services: Services; children: ReactNode }) {
  return <ServicesContext.Provider value={services}>{children}</ServicesContext.Provider>
}

export function useServices(): Services {
  const services = useContext(ServicesContext)
  if (!services) throw new Error('useServices must be used inside <ServicesProvider>')
  return services
}

export function useApi(): ApiService {
  return useServices().api
}
