import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { VitePWA } from 'vite-plugin-pwa'

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    react(),
    VitePWA({
      registerType: 'autoUpdate',
      includeAssets: ['favicon.svg', 'pwa-icon.svg', 'logo.svg'],
      manifest: {
        name: 'BetaDaemon Dashboard',
        short_name: 'BetaDaemon',
        description: 'Metabolic Optimizer and Tracker',
        theme_color: '#0f172a',
        icons: [
          {
            src: 'pwa-icon.svg',
            sizes: '192x192 512x512',
            type: 'image/svg+xml'
          }
        ]
      }
    })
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
