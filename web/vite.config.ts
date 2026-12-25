import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// The Go server (QUIVER_LISTEN, 127.0.0.1:8080 in development) serves the API. In development Vite proxies to it,
// so the browser sees a single origin: the same cookies and CSRF rules as production.
const apiTarget = process.env.QUIVER_API_URL ?? 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [tanstackRouter({ target: 'react', autoCodeSplitting: true }), react(), tailwindcss()],
  resolve: {
    alias: { '@': path.resolve(import.meta.dirname, 'src') },
  },
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/api': { target: apiTarget, changeOrigin: false },
      '/healthz': { target: apiTarget, changeOrigin: false },
      '/readyz': { target: apiTarget, changeOrigin: false },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: false, // keep dist/.gitkeep so the Go embed always has a file; `task web:build` clears old files
    sourcemap: false, // production builds ship without source maps
  },
})
