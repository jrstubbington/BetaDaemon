import { useCallback, useSyncExternalStore } from 'react';

/**
 * Subscribes to a CSS media query and returns whether it currently matches.
 *
 * Implemented with useSyncExternalStore so the browser's MediaQueryList is
 * treated as the source of truth: the snapshot is always read fresh from
 * matchMedia, and change events simply trigger a re-read — no mirrored state
 * that could drift or need effect-time re-syncing.
 *
 * Degrades safely: when `window.matchMedia` is unavailable (SSR, very old
 * browsers) the hook simply reports `false` instead of throwing, so callers
 * can treat the result as "desktop/default" behavior.
 */
const useMediaQuery = (query: string): boolean => {
  const subscribe = useCallback(
    (onStoreChange: () => void) => {
      if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
        return () => {};
      }
      let mql: MediaQueryList;
      try {
        mql = window.matchMedia(query);
      } catch {
        return () => {};
      }
      mql.addEventListener('change', onStoreChange);
      return () => mql.removeEventListener('change', onStoreChange);
    },
    [query]
  );

  const getSnapshot = useCallback((): boolean => {
    try {
      return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
        ? window.matchMedia(query).matches
        : false;
    } catch {
      return false;
    }
  }, [query]);

  const getServerSnapshot = useCallback((): boolean => false, []);

  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot);
};

export default useMediaQuery;
