/**
 * Pure helpers for the "new version available" update check.
 *
 * The build stamps two places with the same string (see vite.config.ts):
 * the bundled `import.meta.env.VITE_APP_VERSION` and the static
 * `/version.json` emitted into dist/. At runtime the checker fetches
 * /version.json and compares; any mismatch means a new UI container has
 * rolled out. Versions are opaque stamps (git short SHA or UTC timestamp),
 * so inequality — not ordering — is the rollout signal.
 */

/** Shape of the static /version.json emitted into dist/ at build time. */
export interface RemoteVersionInfo {
  version?: unknown;
}

/**
 * Returns true when the remotely served version differs from the bundled
 * one and the comparison is meaningful.
 *
 * - `bundledVersion` unset/empty (local dev without a stamp): ignore — a
 *   dev server has no /version.json anyway, and a mismatch must never nag
 *   the developer.
 * - `remoteVersion` missing/non-string/empty: ignore — a malformed payload
 *   or a 404 HTML fallback must never trigger the banner.
 */
export function isVersionOutdated(bundledVersion: string | undefined, remoteVersion: unknown): boolean {
  if (!bundledVersion) return false;
  if (typeof remoteVersion !== 'string' || remoteVersion === '') return false;
  return remoteVersion !== bundledVersion;
}
