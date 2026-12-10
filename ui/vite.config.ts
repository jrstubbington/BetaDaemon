import { execSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

// https://vite.dev/config/
//
// PWA note: installability is provided by the static Web App Manifest
// (public/manifest.webmanifest, linked from index.html with
// crossorigin="use-credentials" so Chrome sends the Authentik session cookie
// when fetching it behind ForwardAuth) plus static PNG icons in
// public/icons/. No service worker is generated on purpose: an
// offline-precaching SW could serve stale API/BG data.

const uiDir = path.dirname(fileURLToPath(import.meta.url))
const distDir = path.resolve(uiDir, 'dist')

/**
 * Build-time version stamp for the "new version available" update check
 * (src/hooks/useVersionCheck.ts). Resolution order:
 *
 *   1. VITE_APP_VERSION from the environment — CI passes the git short SHA
 *      through the BUILD_VERSION Docker build arg (deploy/docker/ui.Dockerfile,
 *      .gitlab-ci.yml build-ui).
 *   2. The git short SHA of the checkout (local `make build`).
 *   3. A UTC timestamp (last resort — the Docker build context excludes .git/).
 *
 * The exact same string is (a) injected into the bundle as
 * import.meta.env.VITE_APP_VERSION and (b) written to dist/version.json, so
 * the runtime comparison always compares like with like.
 */
function resolveBuildVersion(): string {
  const fromEnv = process.env.VITE_APP_VERSION
  if (fromEnv && fromEnv.trim() !== '') return fromEnv
  try {
    const sha = execSync('git rev-parse --short HEAD', { stdio: ['ignore', 'pipe', 'ignore'] }).toString().trim()
    if (sha !== '') return sha
  } catch {
    // not a git checkout (e.g. containerized build) — fall through
  }
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  return (
    `${now.getUTCFullYear()}${pad(now.getUTCMonth() + 1)}${pad(now.getUTCDate())}` +
    `T${pad(now.getUTCHours())}${pad(now.getUTCMinutes())}${pad(now.getUTCSeconds())}Z`
  )
}

const appVersion = resolveBuildVersion()

/**
 * Emits dist/version.json — a tiny static file the deployed UI polls to
 * detect Argo CD rollouts of a newer UI container. Served with
 * Cache-Control: no-store by deploy/docker/nginx.conf.
 */
function versionStampPlugin(): Plugin {
  return {
    name: 'betadaemon-version-stamp',
    writeBundle() {
      fs.mkdirSync(distDir, { recursive: true })
      fs.writeFileSync(path.join(distDir, 'version.json'), `${JSON.stringify({ version: appVersion }, null, 2)}\n`)
    },
  }
}

export default defineConfig({
  plugins: [
    react(),
    versionStampPlugin(),
  ],
  define: {
    // Bundled version stamp; matches dist/version.json byte for byte.
    'import.meta.env.VITE_APP_VERSION': JSON.stringify(appVersion),
  },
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
