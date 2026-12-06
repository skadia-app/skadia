import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'

const API_PROXY_TIMEOUT_MS = 10 * 60 * 1000

export default defineConfig({
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/pinLanguage.ts', './src/test/setup.ts'],
    alias: [{ find: '@', replacement: path.resolve(import.meta.dirname, './src') }],
  },
  plugins: [
    {
      name: 'skadia-long-running-api-proxy',
      configureServer(server) {
        if (!server.httpServer) return
        const httpServer = server.httpServer as typeof server.httpServer & {
          timeout?: number
          requestTimeout?: number
          headersTimeout?: number
        }
        httpServer.timeout = API_PROXY_TIMEOUT_MS
        httpServer.requestTimeout = API_PROXY_TIMEOUT_MS
        httpServer.headersTimeout = API_PROXY_TIMEOUT_MS + 5000
      },
    },
    react(),
    tailwindcss(),
  ],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
    },
  },
  build: {
    // maplibre-gl (~1 MB) and echarts (~600 kB) are irreducible third-party
    // libraries that ship as monolithic bundles. They are lazy-loaded via
    // route-based code splitting, so their size only affects pages that use
    // maps or charts. Gzip sizes are reasonable (277 kB / 202 kB).
    chunkSizeWarningLimit: 1100,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: 'vendor-maplibre', test: /node_modules\/maplibre-gl\// },
            { name: 'vendor-echarts', test: /node_modules\/(echarts|zrender)/ },
            { name: 'vendor-react-pdf', test: /node_modules\/(react-pdf|pdfjs-dist)/ },
            {
              name: 'vendor-core',
              test: /node_modules\/(@tanstack\/react-query|react-router-dom|react-router|date-fns)/,
            },
          ],
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
        timeout: API_PROXY_TIMEOUT_MS,
        proxyTimeout: API_PROXY_TIMEOUT_MS,
        configure: proxy => {
          proxy.on('proxyReq', proxyReq => {
            proxyReq.setTimeout(API_PROXY_TIMEOUT_MS)
          })
          proxy.on('proxyRes', proxyRes => {
            proxyRes.socket?.setTimeout(API_PROXY_TIMEOUT_MS)
          })
        },
      },
    },
  },
})
