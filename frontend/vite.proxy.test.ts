import { describe, expect, it } from 'vitest'
import { apiProxy, DEFAULT_API_TARGET } from './vite.proxy.ts'

describe('apiProxy', () => {
  it.each([
    { name: 'defaults to the local backend', env: {}, target: DEFAULT_API_TARGET },
    { name: 'blank value falls back to the default', env: { API_PROXY_TARGET: '  ' }, target: DEFAULT_API_TARGET },
    { name: 'honours API_PROXY_TARGET', env: { API_PROXY_TARGET: 'http://backend:9000' }, target: 'http://backend:9000' },
  ])('$name', ({ env, target }) => {
    const proxy = apiProxy(env)
    expect(proxy['/api'].target).toBe(target)
    expect(proxy['/healthz'].target).toBe(target)
  })

  it('proxies WebSocket upgrades under /api', () => {
    expect(apiProxy({})['/api'].ws).toBe(true)
  })

  it('keeps the browser Origin so the backend origin check sees the dev server', () => {
    expect(apiProxy({})['/api'].changeOrigin).toBe(false)
  })
})
