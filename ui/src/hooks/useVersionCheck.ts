import { useCallback, useEffect, useState } from 'react';
import { isVersionOutdated, type RemoteVersionInfo } from '../utils/versionCheck';

/** How often the checker re-fetches /version.json while the page stays open. */
const CHECK_INTERVAL_MS = 5 * 60 * 1000;

export interface VersionCheckResult {
  /** True when the served build differs from the running one and the banner should show. */
  updateAvailable: boolean;
  /** Hide the banner for the currently detected remote version. */
  dismissUpdate: () => void;
}

/**
 * Detects UI rollouts: fetches the same-origin /version.json on mount, every
 * 5 minutes, and whenever the tab becomes visible again (covers Argo CD
 * rollouts that happen while the tab is backgrounded). Never force-reloads —
 * the user decides via the banner's Refresh button.
 */
export function useVersionCheck(bundledVersion: string | undefined): VersionCheckResult {
  const [remoteVersion, setRemoteVersion] = useState<string | null>(null);
  const [dismissedVersion, setDismissedVersion] = useState<string | null>(null);

  const check = useCallback(async () => {
    try {
      // no-store: a cached version.json would hide the very rollout we poll for.
      const res = await fetch('/version.json', { cache: 'no-store' });
      if (!res.ok) return; // dev server has no version.json — nothing to compare
      const info = (await res.json()) as RemoteVersionInfo;
      if (typeof info.version === 'string' && info.version !== '') {
        setRemoteVersion(info.version);
      }
    } catch {
      // offline / server restarting — the next tick retries
    }
  }, []);

  useEffect(() => {
    // Initial check deferred to a macrotask (same pattern as SleepTelemetry /
    // ContextTagControl) so no state update can happen synchronously inside
    // the effect body (react-hooks/set-state-in-effect).
    const initial = window.setTimeout(() => {
      void check();
    }, 0);
    const interval = window.setInterval(() => {
      void check();
    }, CHECK_INTERVAL_MS);
    const onVisibilityChange = () => {
      if (!document.hidden) void check();
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      window.clearTimeout(initial);
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, [check]);

  const updateAvailable =
    remoteVersion !== null &&
    isVersionOutdated(bundledVersion, remoteVersion) &&
    dismissedVersion !== remoteVersion;

  // Dismissing only hides the banner for the version seen at dismissal; a
  // later rollout (a different remote version) shows the banner again.
  const dismissUpdate = useCallback(() => {
    setDismissedVersion(remoteVersion);
  }, [remoteVersion]);

  return { updateAvailable, dismissUpdate };
}
