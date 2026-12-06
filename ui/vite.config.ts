import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// https://vite.dev/config/
//
// PWA note: installability is provided by the static Web App Manifest
// (public/manifest.webmanifest, linked from index.html with
// crossorigin="use-credentials" so Chrome sends the Authentik session cookie
// when fetching it behind ForwardAuth) plus static PNG icons in
// public/icons/. No service worker is generated on purpose: an
// offline-precaching SW could serve stale API/BG data.
export default defineConfig({
  plugins: [
    react(),
  ],
  server: {
    proxy: {
      // The UI calls same-origin /api/... (src/api.ts); core registers its
      // routes under /api/... so NO rewrite is needed — forward as-is.
      '/api': {
        target: 'http://localhost:8080',
        changeOrigin: true,
      },
    },
  },
})
