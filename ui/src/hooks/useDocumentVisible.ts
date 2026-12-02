import { useEffect, useState } from 'react';

/**
 * Tracks whether the browser document is currently visible (`!document.hidden`)
 * so background tabs can pause polling timers and heavy SVG/SMIL animations.
 */
export function useDocumentVisible(): boolean {
  const [isVisible, setIsVisible] = useState<boolean>(() =>
    typeof document === 'undefined' ? true : !document.hidden
  );

  useEffect(() => {
    if (typeof document === 'undefined') return;
    const handleVisibilityChange = () => {
      setIsVisible(!document.hidden);
    };
    document.addEventListener('visibilitychange', handleVisibilityChange);
    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, []);

  return isVisible;
}
