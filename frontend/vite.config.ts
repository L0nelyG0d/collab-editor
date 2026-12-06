/// <reference types="vitest/config" />
import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'
import { VitePWA } from 'vite-plugin-pwa'
import { apiProxy } from './vite.proxy.ts'

export default defineConfig(({ mode }) => {
  // Read API_PROXY_TARGET from the shell or from frontend/.env(.local).
  const env = { ...loadEnv(mode, process.cwd(), ''), ...process.env }
  return {
    plugins: [
      react(),
      // App shell for offline reloads (#12): the built files are precached and
      // every page navigation falls back to index.html. The API and the sync
      // socket are never cached: documents live in IndexedDB instead.
      VitePWA({
        registerType: 'autoUpdate',
        injectRegister: 'auto',
        includeAssets: ['favicon.svg'],
        manifest: {
          name: 'Collab editor',
          short_name: 'Collab',
          description: 'Write documents together, each in your own ink.',
          theme_color: '#DDE3EA',
          background_color: '#DDE3EA',
          display: 'standalone',
          start_url: '/',
          icons: [{ src: '/favicon.svg', sizes: 'any', type: 'image/svg+xml', purpose: 'any' }],
        },
        workbox: {
          globPatterns: ['**/*.{js,css,html,svg,woff2}'],
          navigateFallback: '/index.html',
          navigateFallbackDenylist: [/^\/api\//, /^\/healthz/],
          cleanupOutdatedCaches: true,
        },
      }),
    ],
    server: { port: 5173, proxy: apiProxy(env) },
    build: {
      rolldownOptions: {
        output: {
          // The editor route is already lazy; splitting its vendors keeps every
          // chunk under 500 kB and lets them cache independently.
          codeSplitting: {
            groups: [
              // React first and on its own: the entry needs it, and the editor
              // groups below must not pull it in with their dependencies.
              { name: 'vendor-react', test: /node_modules[\\/](react|react-dom|scheduler|use-sync-external-store|react-router|react-router-dom)[\\/]/, priority: 40 },
              { name: 'vendor-yjs', test: /node_modules[\\/](yjs|y-protocols|y-indexeddb|lib0)[\\/]/, priority: 30 },
              { name: 'vendor-prosemirror', test: /node_modules[\\/](prosemirror-[a-z-]+|orderedmap|rope-sequence|w3c-keyname|linkifyjs)[\\/]/, priority: 20 },
              { name: 'vendor-tiptap', test: /node_modules[\\/]@tiptap[\\/]/, priority: 10 },
            ],
          },
        },
      },
    },
    preview: { proxy: apiProxy(env) },
    test: {
      environment: 'jsdom',
      setupFiles: ['./src/test/setup.ts'],
      include: ['src/**/*.test.{ts,tsx}', '*.test.ts'],
      // CSS is skipped in tests, except the sheets the contrast test reads as text.
      css: { include: [/styles[\\/]global\.css/, /editor[\\/]SidePanel\.css/] },
    },
  }
})
