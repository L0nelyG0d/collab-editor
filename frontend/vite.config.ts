/// <reference types="vitest/config" />
import { defineConfig, loadEnv } from 'vite'
import react from '@vitejs/plugin-react'
import { apiProxy } from './vite.proxy.ts'

export default defineConfig(({ mode }) => {
  // Read API_PROXY_TARGET from the shell or from frontend/.env(.local).
  const env = { ...loadEnv(mode, process.cwd(), ''), ...process.env }
  return {
    plugins: [react()],
    server: { port: 5173, proxy: apiProxy(env) },
    build: {
      rolldownOptions: {
        output: {
          // The editor route is already lazy; splitting its vendors keeps every
          // chunk under 500 kB and lets them cache independently.
          codeSplitting: {
            // Without this, a group pulls in its dependencies (React too), and the entry would load them.
            includeDependenciesRecursively: false,
            groups: [
              { name: 'vendor-yjs', test: /node_modules[\\/](yjs|y-protocols|y-indexeddb|lib0|@tiptap[\\/]y-tiptap)[\\/]/ },
              { name: 'vendor-prosemirror', test: /node_modules[\\/](prosemirror-[a-z-]+|orderedmap|rope-sequence|w3c-keyname|linkifyjs)[\\/]/ },
              { name: 'vendor-tiptap', test: /node_modules[\\/]@tiptap[\\/]/ },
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
      css: false,
    },
  }
})
