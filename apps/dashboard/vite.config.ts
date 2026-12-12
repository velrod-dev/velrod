import path from 'path'
import tailwindcss from '@tailwindcss/vite'
import { tanstackRouter } from '@tanstack/router-plugin/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// In production the Go binary serves the dashboard and the API from one origin; in dev, Vite forwards to `velrod api`,
// whose certificate is its own, so nothing vouches for it
const apiProxy = Object.fromEntries(
  ['/api', '/healthz', '/readyz'].map((prefix) => [prefix, { target: 'https://127.0.0.1:8443', secure: false }]),
)

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    // Must come before the React plugin so route files are transformed first
    tanstackRouter({ target: 'react', autoCodeSplitting: true }),
    react(),
    tailwindcss(),
  ],
  resolve: {
    alias: {
      '@': path.resolve(import.meta.dirname, './src'),
    },
  },
  // The preview server reuses server.proxy by default
  server: { proxy: apiProxy },
})
