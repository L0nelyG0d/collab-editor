import type { ProxyOptions } from 'vite'

export const DEFAULT_API_TARGET = 'http://localhost:8080'

/**
 * Dev-server proxy for the Go backend. Everything under /api goes to the
 * backend, including the WebSocket upgrade on /api/documents/{id}/ws.
 * Override the target with API_PROXY_TARGET (e.g. API_PROXY_TARGET=http://localhost:9090 npm run dev).
 */
export function apiProxy(env: Record<string, string | undefined>): Record<string, ProxyOptions> {
  const target = env.API_PROXY_TARGET?.trim() || DEFAULT_API_TARGET
  return {
    '/api': { target, changeOrigin: false, ws: true },
    '/healthz': { target, changeOrigin: false },
  }
}
